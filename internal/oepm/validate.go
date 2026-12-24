package oepm

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

const (
	MinInicio      = 0
	MaxInicio      = 1<<31 - 1 // OEPM parses the offset as a 32-bit integer
	MinFin         = 1
	MaxFin         = 200
	DefaultFin     = 20
	MaxTextLength  = 256
	MaxFieldLength = 128
	MaxVienaItems  = 10
)

// denominacionOperator is the default match operator of the official BOPI search form.
// OEPM returns no rows when denominacionTexto is sent without an operator.
const denominacionOperator = "Contenga"

var cveRe = regexp.MustCompile(`^CVE-BOPI-T[1-3]-[0-9]{8}-[0-9]{8}$`)

// ValidateTomo restricts Tomo to 1, 2, or 3.
func ValidateTomo(tomo int) error {
	if tomo < 1 || tomo > 3 {
		return &ValidationError{Message: "tomo must be 1, 2, or 3"}
	}
	return nil
}

// ValidateISODate validates a strict YYYY-MM-DD calendar date.
func ValidateISODate(s string) (string, error) {
	if safe.HasInvalidInput(s) || strings.TrimSpace(s) != s || len(s) != 10 {
		return "", &ValidationError{Message: "fecha must be an ISO date in YYYY-MM-DD format"}
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil || t.Format("2006-01-02") != s || t.Year() < 1 {
		return "", &ValidationError{Message: "fecha must be a valid ISO date in YYYY-MM-DD format"}
	}
	return s, nil
}

// FormatOEPMDate converts an ISO YYYY-MM-DD date to OEPM's DD-MM-YYYY path format.
func FormatOEPMDate(iso string) (string, error) {
	valid, err := ValidateISODate(iso)
	if err != nil {
		return "", err
	}
	t, _ := time.Parse("2006-01-02", valid)
	return t.Format("02-01-2006"), nil
}

// ValidateCVE validates an OEPM BOPI CVE identifier.
func ValidateCVE(cve string) error {
	if safe.HasInvalidInput(cve) || !cveRe.MatchString(cve) {
		return &ValidationError{Message: "cve must match CVE-BOPI-T<1|2|3>-<YYYYMMDD>-<8 digits>"}
	}
	return nil
}

// ValidateFilterText rejects invalid UTF-8, controls/BiDi, effectively empty text,
// and overlong user filters.
func ValidateFilterText(name, value string, maxLen int) error {
	if value == "" {
		return nil
	}
	if safe.HasInvalidInput(value) {
		return &ValidationError{Message: fmt.Sprintf("%s contains invalid UTF-8, control, or BiDi characters", name)}
	}
	if safe.IsEffectivelyEmpty(value) {
		return &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
	}
	if len([]rune(value)) > maxLen {
		return &ValidationError{Message: fmt.Sprintf("%s exceeds %d characters", name, maxLen)}
	}
	return nil
}

// tomoFilter describes a filter that is meaningful on one Tomo only.
type tomoFilter struct {
	name string
	tomo int
	set  bool
}

// validateTomoFilters rejects filters that do not apply to the requested Tomo. OEPM
// silently ignores most of them and would present unfiltered rows as matches.
func validateTomoFilters(f SearchFilters) error {
	for _, flt := range []tomoFilter{
		{"denominacion", 1, f.Denominacion != ""},
		{"niza", 1, f.Niza != ""},
		{"viena", 1, len(f.Viena) > 0},
		{"inventor", 2, f.Inventor != ""},
		{"cip", 2, f.CIP != ""},
		{"locarno", 3, f.Locarno != ""},
		{"ley", 3, f.Ley != ""},
	} {
		if flt.set && flt.tomo != f.Tomo {
			return &ValidationError{Message: fmt.Sprintf("%s applies only to Tomo %d, not Tomo %d", flt.name, flt.tomo, f.Tomo)}
		}
	}
	if f.Subcapitulo != "" && f.Capitulo == "" {
		return &ValidationError{Message: "subcapitulo requires capitulo; OEPM ignores it otherwise"}
	}
	return nil
}

func validateDateRange(desde, hasta string) error {
	if desde != "" {
		if _, err := ValidateISODate(desde); err != nil {
			return &ValidationError{Message: "fecha-desde must be a valid ISO date in YYYY-MM-DD format"}
		}
	}
	if hasta == "" {
		return nil
	}
	if _, err := ValidateISODate(hasta); err != nil {
		return &ValidationError{Message: "fecha-hasta must be a valid ISO date in YYYY-MM-DD format"}
	}
	if desde == "" {
		return &ValidationError{Message: "fecha-hasta requires fecha-desde; OEPM ignores it otherwise"}
	}
	if hasta < desde {
		return &ValidationError{Message: "fecha-hasta must not be earlier than fecha-desde"}
	}
	return nil
}

// ValidateSearchFilters validates all search filters and pagination bounds.
func ValidateSearchFilters(f SearchFilters) error {
	if err := ValidateTomo(f.Tomo); err != nil {
		return err
	}
	fields := []struct {
		name string
		val  string
		max  int
	}{
		{"text", f.Texto, MaxTextLength},
		{"denominacion", f.Denominacion, MaxTextLength},
		{"titular", f.Titular, MaxFieldLength},
		{"inventor", f.Inventor, MaxFieldLength},
		{"numero-solicitud", f.NumeroSolicitud, 64},
		{"modalidad", f.Modalidad, 16},
		{"capitulo", f.Capitulo, 16},
		{"subcapitulo", f.Subcapitulo, 16},
		{"niza", f.Niza, 16},
		{"cip", f.CIP, 32},
		{"locarno", f.Locarno, 32},
		{"ley", f.Ley, 16},
	}
	hasFilter := false
	for _, fld := range fields {
		if fld.val != "" {
			hasFilter = true
		}
		if err := ValidateFilterText(fld.name, fld.val, fld.max); err != nil {
			return err
		}
	}
	if len(f.Viena) > 0 {
		hasFilter = true
	}
	if len(f.Viena) > MaxVienaItems {
		return &ValidationError{Message: fmt.Sprintf("viena accepts at most %d classifications", MaxVienaItems)}
	}
	for _, v := range f.Viena {
		if safe.HasInvalidInput(v) || safe.IsEffectivelyEmpty(v) || len([]rune(v)) > 32 {
			return &ValidationError{Message: "viena contains an invalid classification"}
		}
	}
	if f.FechaDesde != "" {
		hasFilter = true
	}
	if err := validateDateRange(f.FechaDesde, f.FechaHasta); err != nil {
		return err
	}
	if !hasFilter {
		return &ValidationError{Message: "search requires at least one filter (for example text, titular, or fecha-desde)"}
	}
	if err := validateTomoFilters(f); err != nil {
		return err
	}
	if f.Inicio < MinInicio || f.Inicio > MaxInicio {
		return &ValidationError{Message: fmt.Sprintf("inicio (row offset) must be between %d and %d", MinInicio, MaxInicio)}
	}
	if f.Fin < MinFin || f.Fin > MaxFin {
		return &ValidationError{Message: fmt.Sprintf("fin (page size) must be between %d and %d", MinFin, MaxFin)}
	}
	if f.Orden != 0 && f.Orden != 1 {
		return &ValidationError{Message: "orden must be 0 or 1"}
	}
	return nil
}

// BuildSearchBody constructs the complete BusquedaAnotacionBody payload.
func BuildSearchBody(f SearchFilters) BusquedaAnotacionBody {
	viena := make([]string, len(f.Viena))
	copy(viena, f.Viena)
	operator := ""
	if f.Denominacion != "" {
		operator = denominacionOperator
	}
	return BusquedaAnotacionBody{
		Tomo:                  fmt.Sprintf("%d", f.Tomo),
		TextoBusqueda:         f.Texto,
		FechaPublicacionDesde: f.FechaDesde,
		FechaPublicacionHasta: f.FechaHasta,
		Denominacion:          operator,
		DenominacionTexto:     f.Denominacion,
		SolicitanteTitular:    f.Titular,
		Inventor:              f.Inventor,
		NumeroSolicitud:       f.NumeroSolicitud,
		SelectedModalidadID:   f.Modalidad,
		SelectedCapituloID:    f.Capitulo,
		SelectedsubCapituloID: f.Subcapitulo,
		SelectedLeyID:         f.Ley,
		ClasificacionLocarno:  f.Locarno,
		ClasificacionNiza:     f.Niza,
		ClasificacionCIP:      f.CIP,
		ClasificacionViena:    viena,
	}
}
