package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/oepm-cli/internal/oepm"
	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

const defaultCommandTimeout = oepm.DefaultTimeout

// App encapsulates CLI dependencies for testable execution.
type App struct {
	Version string
	Client  *oepm.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *oepm.Client, in io.Reader, out io.Writer) error
}

// Run executes the CLI command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = oepm.NewClient()
	}
	if a.Version == "" {
		a.Version = "dev"
	}
	if len(args) == 0 {
		if err := writeBytesContext(ctx, a.Stdout, []byte(usageText)); err != nil {
			return writeError(ctx, a.Stderr, false, err)
		}
		return ExitOK
	}
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return writeError(ctx, a.Stderr, EffectiveHumanFlag(rest), &oepm.ValidationError{Message: fmt.Sprintf("unexpected argument for %s", cmd)})
		}
		if err := writeBytesContext(ctx, a.Stdout, []byte(usageText)); err != nil {
			return writeError(ctx, a.Stderr, false, err)
		}
		return ExitOK
	case "help":
		return a.runHelp(ctx, rest)
	case "version", "--version":
		return a.runVersion(ctx, rest)
	case "latest":
		return a.runLatest(ctx, rest)
	case "date":
		return a.runDate(ctx, rest)
	case "search":
		return a.runSearch(ctx, rest)
	case "catalog":
		return a.runCatalog(ctx, rest)
	case "cve":
		return a.runCVE(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	default:
		return writeError(ctx, a.Stderr, EffectiveHumanFlag(args), &oepm.ValidationError{Message: fmt.Sprintf("unknown command %s (run 'oepm help' for usage)", safe.QuoteInput(cmd))})
	}
}

func (a *App) runHelp(ctx context.Context, args []string) int {
	if len(args) == 0 {
		if err := writeBytesContext(ctx, a.Stdout, []byte(usageText)); err != nil {
			return writeError(ctx, a.Stderr, false, err)
		}
		return ExitOK
	}
	if len(args) > 1 {
		return writeError(ctx, a.Stderr, EffectiveHumanFlag(args), &oepm.ValidationError{Message: "help accepts at most one command name"})
	}
	if strings.HasPrefix(args[0], "-") {
		return writeError(ctx, a.Stderr, EffectiveHumanFlag(args), &oepm.ValidationError{Message: fmt.Sprintf("unknown flag %s for help", safe.QuoteInput(args[0]))})
	}
	text, ok := commandHelpText(args[0])
	if !ok {
		return writeError(ctx, a.Stderr, false, &oepm.ValidationError{Message: fmt.Sprintf("unknown help topic %s", safe.QuoteInput(args[0]))})
	}
	if err := writeBytesContext(ctx, a.Stdout, []byte(text)); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runVersion(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("version")
	var human bool
	fs.BoolVar(&human, "human", false, "human-readable output")
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, nil)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if len(pos) > 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "unexpected positional argument for version"})
	}
	if human {
		if err := writeBytesContext(ctx, a.Stdout, []byte(fmt.Sprintf("oepm-cli %s\n", sanitizeText(a.Version)))); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(ctx, a.Stdout, map[string]string{"name": "oepm-cli", "version": a.Version}); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return writeError(ctx, a.Stderr, EffectiveHumanFlag(args), &oepm.ValidationError{Message: "mcp does not accept arguments"})
	}
	if a.RunMCP == nil {
		return writeError(ctx, a.Stderr, false, fmt.Errorf("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runLatest(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("latest")
	var (
		tomoStr string
		human   bool
		timeout time.Duration
	)
	fs.StringVar(&tomoStr, "tomo", "", "BOPI Tomo (1, 2, or 3)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")
	valFlags := map[string]bool{"--tomo": true, "-tomo": true, "--timeout": true, "-timeout": true}
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, valFlags)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "latest does not accept positional arguments (use --tomo)"})
	}
	if tomoStr == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--tomo is required (1, 2, or 3)"})
	}
	tomo, err := parseStrictBase10Int(tomoStr, "tomo")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := oepm.ValidateTomo(tomo); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.Latest(reqCtx, tomo)
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := reqCtx.Err(); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if human {
		if err := renderLatestHuman(reqCtx, a.Stdout, res); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(reqCtx, a.Stdout, res); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runDate(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("date")
	var (
		tomoStr string
		fecha   string
		human   bool
		timeout time.Duration
	)
	fs.StringVar(&tomoStr, "tomo", "", "BOPI Tomo (1, 2, or 3)")
	fs.StringVar(&fecha, "fecha", "", "publication date in ISO YYYY-MM-DD format")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")
	valFlags := map[string]bool{
		"--tomo": true, "-tomo": true, "--fecha": true, "-fecha": true,
		"--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, valFlags)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "date does not accept positional arguments (use --tomo and --fecha)"})
	}
	if tomoStr == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--tomo is required (1, 2, or 3)"})
	}
	if fecha == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--fecha is required (ISO YYYY-MM-DD)"})
	}
	tomo, err := parseStrictBase10Int(tomoStr, "tomo")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := oepm.ValidateTomo(tomo); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if _, err := oepm.ValidateISODate(fecha); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.ByDate(reqCtx, tomo, fecha)
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := reqCtx.Err(); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if human {
		if err := renderDateHuman(reqCtx, a.Stdout, res); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(reqCtx, a.Stdout, res); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runSearch(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("search")
	var (
		tomoStr, text, denominacion, titular, inventor, numSolicitud string
		modalidad, capitulo, subcapitulo, niza, cip, vienaRaw        string
		locarno, ley, fechaDesde, fechaHasta                         string
		inicioStr, finStr, ordenStr                                  string
		human                                                        bool
		timeout                                                      time.Duration
	)
	fs.StringVar(&tomoStr, "tomo", "", "BOPI Tomo (1, 2, or 3)")
	fs.StringVar(&text, "text", "", "free-text search term")
	fs.StringVar(&denominacion, "denominacion", "", "trademark name contains this text (Tomo 1 only)")
	fs.StringVar(&titular, "titular", "", "applicant/titleholder filter")
	fs.StringVar(&inventor, "inventor", "", "inventor filter (Tomo 2 only)")
	fs.StringVar(&numSolicitud, "numero-solicitud", "", "application number filter")
	fs.StringVar(&modalidad, "modalidad", "", "modality identifier")
	fs.StringVar(&capitulo, "capitulo", "", "chapter identifier")
	fs.StringVar(&subcapitulo, "subcapitulo", "", "subchapter identifier (requires --capitulo)")
	fs.StringVar(&niza, "niza", "", "Nice classification (Tomo 1 only)")
	fs.StringVar(&cip, "cip", "", "IPC/CIP classification (Tomo 2 only)")
	fs.StringVar(&vienaRaw, "viena", "", "comma-separated Vienna codes in compact digits, such as 260101 (Tomo 1 only)")
	fs.StringVar(&locarno, "locarno", "", "Locarno classification (Tomo 3 only)")
	fs.StringVar(&ley, "ley", "", "law identifier from 'oepm catalog --tomo 3' (Tomo 3 only)")
	fs.StringVar(&fechaDesde, "fecha-desde", "", "earliest publication date, ISO YYYY-MM-DD")
	fs.StringVar(&fechaHasta, "fecha-hasta", "", "latest publication date, ISO YYYY-MM-DD (requires --fecha-desde)")
	fs.StringVar(&inicioStr, "inicio", "0", "row offset, starting at 0")
	fs.StringVar(&finStr, "fin", strconv.Itoa(oepm.DefaultFin), "page size (1..200)")
	fs.StringVar(&ordenStr, "orden", "0", "sort by publication date: 0 = newest first, 1 = oldest first")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")
	valFlags := map[string]bool{
		"--tomo": true, "-tomo": true, "--text": true, "-text": true,
		"--denominacion": true, "-denominacion": true, "--titular": true, "-titular": true,
		"--inventor": true, "-inventor": true, "--numero-solicitud": true, "-numero-solicitud": true,
		"--modalidad": true, "-modalidad": true, "--capitulo": true, "-capitulo": true,
		"--subcapitulo": true, "-subcapitulo": true, "--niza": true, "-niza": true,
		"--cip": true, "-cip": true, "--viena": true, "-viena": true,
		"--locarno": true, "-locarno": true, "--ley": true, "-ley": true,
		"--fecha-desde": true, "-fecha-desde": true, "--fecha-hasta": true, "-fecha-hasta": true,
		"--inicio": true, "-inicio": true, "--fin": true, "-fin": true,
		"--orden": true, "-orden": true, "--timeout": true, "-timeout": true,
	}
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, valFlags)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "search does not accept positional arguments (use filters such as --text)"})
	}
	if tomoStr == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--tomo is required (1, 2, or 3)"})
	}
	tomo, err := parseStrictBase10Int(tomoStr, "tomo")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	inicio, err := parseStrictBase10Int(inicioStr, "inicio")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	fin, err := parseStrictBase10Int(finStr, "fin")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	orden, err := parseStrictBase10Int(ordenStr, "orden")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	var viena []string
	if vienaRaw != "" {
		for _, part := range strings.Split(vienaRaw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--viena contains an empty classification"})
			}
			viena = append(viena, part)
		}
	}
	filters := oepm.SearchFilters{
		Tomo:            tomo,
		Texto:           text,
		Denominacion:    denominacion,
		Titular:         titular,
		Inventor:        inventor,
		NumeroSolicitud: numSolicitud,
		Modalidad:       modalidad,
		Capitulo:        capitulo,
		Subcapitulo:     subcapitulo,
		Niza:            niza,
		CIP:             cip,
		Viena:           viena,
		Locarno:         locarno,
		Ley:             ley,
		FechaDesde:      fechaDesde,
		FechaHasta:      fechaHasta,
		Inicio:          inicio,
		Fin:             fin,
		Orden:           orden,
	}
	if err := oepm.ValidateSearchFilters(filters); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.Search(reqCtx, filters)
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := reqCtx.Err(); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if human {
		if err := renderSearchHuman(reqCtx, a.Stdout, res); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(reqCtx, a.Stdout, res); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runCatalog(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("catalog")
	var (
		tomoStr string
		human   bool
		timeout time.Duration
	)
	fs.StringVar(&tomoStr, "tomo", "", "BOPI Tomo (1, 2, or 3)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")
	valFlags := map[string]bool{"--tomo": true, "-tomo": true, "--timeout": true, "-timeout": true}
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, valFlags)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "catalog does not accept positional arguments (use --tomo)"})
	}
	if tomoStr == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--tomo is required (1, 2, or 3)"})
	}
	tomo, err := parseStrictBase10Int(tomoStr, "tomo")
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := oepm.ValidateTomo(tomo); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.Catalog(reqCtx, tomo)
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := reqCtx.Err(); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if human {
		if err := renderCatalogHuman(reqCtx, a.Stdout, res); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(reqCtx, a.Stdout, res); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runCVE(ctx context.Context, args []string) int {
	humanHint := EffectiveHumanFlag(args)
	fs := newFlagSet("cve")
	var (
		cveFlag string
		human   bool
		timeout time.Duration
	)
	fs.StringVar(&cveFlag, "cve", "", "CVE identifier (alternative to positional argument)")
	fs.BoolVar(&human, "human", false, "human-readable output")
	fs.DurationVar(&timeout, "timeout", defaultCommandTimeout, "request timeout")
	valFlags := map[string]bool{"--cve": true, "-cve": true, "--timeout": true, "-timeout": true}
	pos, err := parseFlags(fs, args, map[string]bool{"--human": true, "-human": true}, valFlags)
	if err != nil {
		return writeError(ctx, a.Stderr, humanHint, err)
	}
	if timeout <= 0 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "--timeout must be greater than 0"})
	}
	if len(pos) > 1 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "cve accepts at most one CVE identifier"})
	}
	if cveFlag != "" && len(pos) == 1 {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "specify CVE either positionally or with --cve, not both"})
	}
	cve := cveFlag
	if len(pos) == 1 {
		cve = pos[0]
	}
	if cve == "" {
		return writeError(ctx, a.Stderr, human, &oepm.ValidationError{Message: "CVE identifier is required (usage: oepm cve <cve>)"})
	}
	if err := oepm.ValidateCVE(cve); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := a.Client.CVE(reqCtx, cve)
	if err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if err := reqCtx.Err(); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	if human {
		if err := renderCVEHuman(reqCtx, a.Stdout, res); err != nil {
			return writeError(ctx, a.Stderr, true, err)
		}
		return ExitOK
	}
	if err := writeJSON(reqCtx, a.Stdout, res); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseStrictBase10Int(raw, flagName string) (int, error) {
	if safe.HasInvalidInput(raw) {
		return 0, &oepm.ValidationError{Message: fmt.Sprintf("invalid --%s: contains invalid UTF-8, control, or BiDi characters", flagName)}
	}
	if raw == "" {
		return 0, &oepm.ValidationError{Message: fmt.Sprintf("--%s must not be empty", flagName)}
	}
	start := 0
	if raw[0] == '-' {
		start = 1
		if len(raw) == 1 {
			return 0, &oepm.ValidationError{Message: fmt.Sprintf("invalid --%s: expected base-10 integer", flagName)}
		}
	}
	digits := raw[start:]
	if len(digits) > 1 && digits[0] == '0' {
		return 0, &oepm.ValidationError{Message: fmt.Sprintf("invalid --%s: leading zeros are not allowed (base-10 integer expected)", flagName)}
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, &oepm.ValidationError{Message: fmt.Sprintf("invalid --%s: expected base-10 integer", flagName)}
		}
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, &oepm.ValidationError{Message: fmt.Sprintf("invalid --%s: integer out of range", flagName)}
	}
	return v, nil
}

// EffectiveHumanFlag mirrors Go's bool flag parsing (strconv.ParseBool, respecting "--").
func EffectiveHumanFlag(args []string) bool {
	human := false
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if tok == "--human" || tok == "-human" {
			human = true
			continue
		}
		if strings.HasPrefix(tok, "--human=") || strings.HasPrefix(tok, "-human=") {
			idx := strings.IndexByte(tok, '=')
			if v, err := strconv.ParseBool(tok[idx+1:]); err == nil {
				human = v
			}
		}
	}
	return human
}

func canonicalFlagName(tok string) string {
	return "--" + strings.TrimLeft(tok, "-")
}

func validateFlagValue(canon, val string) error {
	if !utf8.ValidString(val) {
		return &oepm.ValidationError{Message: fmt.Sprintf("%s contains invalid UTF-8", canon)}
	}
	if safe.HasInvalidInput(val) {
		return &oepm.ValidationError{Message: fmt.Sprintf("%s contains control or BiDi characters", canon)}
	}
	if safe.IsEffectivelyEmpty(val) {
		return &oepm.ValidationError{Message: fmt.Sprintf("%s must not be empty", canon)}
	}
	return nil
}

func parseFlags(fs *flag.FlagSet, args []string, boolFlags, valFlags map[string]bool) ([]string, error) {
	var flagArgs []string
	var posArgs []string
	seenFlags := map[string]bool{}

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			posArgs = append(posArgs, tok)
			continue
		}
		if tok == "-h" || tok == "--help" {
			return nil, &oepm.ValidationError{Message: fmt.Sprintf("run 'oepm help %s' for command usage", fs.Name())}
		}
		if eq := strings.IndexByte(tok, '='); eq >= 0 {
			name := tok[:eq]
			val := tok[eq+1:]
			canon := canonicalFlagName(name)
			if valFlags[name] {
				if seenFlags[canon] {
					return nil, &oepm.ValidationError{Message: fmt.Sprintf("duplicate flag %s", canon)}
				}
				seenFlags[canon] = true
				if err := validateFlagValue(canon, val); err != nil {
					return nil, err
				}
				flagArgs = append(flagArgs, tok)
				continue
			}
			if boolFlags[name] {
				if seenFlags[canon] {
					return nil, &oepm.ValidationError{Message: fmt.Sprintf("duplicate flag %s", canon)}
				}
				seenFlags[canon] = true
				if _, err := strconv.ParseBool(val); err != nil {
					return nil, &oepm.ValidationError{Message: fmt.Sprintf("invalid boolean value for %s", canon)}
				}
				flagArgs = append(flagArgs, tok)
				continue
			}
			return nil, &oepm.ValidationError{Message: fmt.Sprintf("unknown flag %s", safe.QuoteInput(name))}
		}
		if boolFlags[tok] {
			canon := canonicalFlagName(tok)
			if seenFlags[canon] {
				return nil, &oepm.ValidationError{Message: fmt.Sprintf("duplicate flag %s", canon)}
			}
			seenFlags[canon] = true
			flagArgs = append(flagArgs, tok)
			continue
		}
		if valFlags[tok] {
			canon := canonicalFlagName(tok)
			if seenFlags[canon] {
				return nil, &oepm.ValidationError{Message: fmt.Sprintf("duplicate flag %s", canon)}
			}
			seenFlags[canon] = true
			if i+1 >= len(args) {
				return nil, &oepm.ValidationError{Message: fmt.Sprintf("flag %s requires a value", tok)}
			}
			next := args[i+1]
			if next == "--" || (strings.HasPrefix(next, "-") && next != "-") {
				return nil, &oepm.ValidationError{Message: fmt.Sprintf("flag %s requires a value (use %s=<value> for a literal leading dash)", tok, tok)}
			}
			if err := validateFlagValue(canon, next); err != nil {
				return nil, err
			}
			flagArgs = append(flagArgs, tok, next)
			i++
			continue
		}
		return nil, &oepm.ValidationError{Message: fmt.Sprintf("unknown flag %s", safe.QuoteInput(tok))}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, &oepm.ValidationError{Message: err.Error()}
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}

const usageText = `oepm — Spain OEPM BOPI REST API CLI & read-only stdio MCP server

Usage:
  oepm <command> [flags]

Commands:
  latest             Fetch the latest BOPI publication metadata for a Tomo (1, 2, or 3)
  date               Fetch BOPI publication metadata for a Tomo and ISO date (YYYY-MM-DD)
  search             Search BOPI annotations/marks/patents/designs (POST /buscarAnotaciones)
  catalog            List chapters, laws (Tomo 3), and modalities for a Tomo
  cve                Verify a BOPI CVE via buscarPublicacionesCve and paginascsv/cargar
  mcp                Run the strictly read-only JSON-RPC 2.0 MCP server over stdio
  version            Print CLI version
  help [command]     Show general or per-command help (plain text)

Common flags:
  --human            Terminal-safe human output with source attribution (default: JSON)
  --timeout <dur>    Network and response-processing deadline (default: 60s)

Environment:
  OEPM_BASE_URL      Loopback-only local override for testing (http://localhost:<port>,
                     127.0.0.1, or [::1]); blank or non-loopback values fail closed (exit 2).

Attribution:
  Origen de los datos: Oficina Española de Patentes y Marcas
  https://sede.oepm.gob.es/eSede/datos/es/aviso-legal/

Exit codes:
  0  Success
  1  Upstream, network, rate-limit (403/429), malformed response, or stdout write error
  2  Invalid arguments, flags, dates, CVEs, or invalid OEPM_BASE_URL
  3  Publication or CVE not found
`

const searchHelpText = `Usage: oepm search --tomo <1|2|3> <filters> [--inicio 0] [--fin 20] [--orden 0|1] [--human] [--timeout 60s]
Search BOPI annotations with the complete BusquedaAnotacionBody payload (POST /buscarAnotaciones).
At least one filter is required.

Filters for every Tomo:
  --text <term>             Free text
  --titular <text>          Applicant or titleholder
  --numero-solicitud <id>   Application number
  --modalidad <id>          Modality identifier (see 'oepm catalog')
  --capitulo <id>           Chapter identifier (see 'oepm catalog')
  --subcapitulo <id>        Subchapter identifier (requires --capitulo)
  --fecha-desde <date>      Earliest publication date (YYYY-MM-DD)
  --fecha-hasta <date>      Latest publication date (requires --fecha-desde)

Tomo 1 only (trademarks):
  --denominacion <text>     Trademark name contains this text
  --niza <class>            Nice class
  --viena <c1,c2>           Vienna codes in compact digits (260101, not 26.01.01)

Tomo 2 only (inventions):
  --inventor <text>         Inventor
  --cip <class>             IPC/CIP class

Tomo 3 only (designs):
  --locarno <class>         Locarno class
  --ley <id>                Law identifier (see 'oepm catalog --tomo 3')

A filter used with another Tomo exits with code 2, because OEPM would ignore it and
return unfiltered rows. OEPM has no title filter for Tomo 2 or 3.

Paging and order:
  --inicio <n>              Row offset, starting at 0
  --fin <n>                 Page size, 1..200 (default 20); not an end index
                            Next page: add --fin to --inicio
  --orden <0|1>             0 = newest first (default), 1 = oldest first
`

func commandHelpText(cmd string) (string, bool) {
	switch cmd {
	case "latest":
		return "Usage: oepm latest --tomo <1|2|3> [--human] [--timeout 60s]\n" +
			"Fetch the latest BOPI publication metadata (GET /ultimasPublicaciones).\n", true
	case "date":
		return "Usage: oepm date --tomo <1|2|3> --fecha <YYYY-MM-DD> [--human] [--timeout 60s]\n" +
			"Fetch BOPI publication metadata for a date (GET /publicacionesBopiTomoYFecha).\n" +
			"Input dates use ISO YYYY-MM-DD; the CLI formats them to OEPM's DD-MM-YYYY path.\n" +
			"Exits with code 3 when no bulletin was published that day.\n", true
	case "search":
		return searchHelpText, true
	case "catalog":
		return "Usage: oepm catalog --tomo <1|2|3> [--human] [--timeout 60s]\n" +
			"List chapters, laws (Tomo 3), and modalities (capitulosTomo*/modalidadesTomo*/leyesTomo3).\n", true
	case "cve":
		return "Usage: oepm cve <CVE> [--human] [--timeout 60s]\n" +
			"       oepm cve --cve <CVE> [--human] [--timeout 60s]\n" +
			"Verify a BOPI CVE (GET /buscarPublicacionesCve/<cve> + POST /paginascsv/cargar).\n" +
			"Exits with code 3 when OEPM does not know the CVE.\n" +
			"Expected format: CVE-BOPI-T<1|2|3>-<YYYYMMDD>-<8 digits>.\n", true
	case "mcp":
		return "Usage: oepm mcp\nRun the strictly read-only JSON-RPC 2.0 MCP server over stdin/stdout (newline-delimited).\n", true
	case "version":
		return "Usage: oepm version [--human]\nPrint the CLI version (JSON by default, plain text with --human).\n", true
	case "help":
		return "Usage: oepm help [command]\nShow general usage or detailed help for one command (latest, date, search, catalog, cve, mcp, version, help).\n", true
	default:
		return "", false
	}
}
