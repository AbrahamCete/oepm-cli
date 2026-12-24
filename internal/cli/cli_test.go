package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AbrahamCete/oepm-cli/internal/oepm"
)

type cliHarness struct {
	app    *App
	stdout bytes.Buffer
	stderr bytes.Buffer
	hits   *atomic.Int32
}

func newHarness(t *testing.T, handler http.HandlerFunc) (*cliHarness, *httptest.Server) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	h := &cliHarness{hits: &hits}
	h.app = &App{
		Version: "0.1.0",
		Client:  oepm.NewClient(oepm.WithBaseURL(srv.URL), oepm.WithRetryDelay(0)),
		Stdin:   strings.NewReader(""),
		Stdout:  &h.stdout,
		Stderr:  &h.stderr,
	}
	h.app.RunMCP = func(ctx context.Context, c *oepm.Client, in io.Reader, out io.Writer) error { return nil }
	return h, srv
}

func defaultHandler(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/ultimasPublicaciones":
		_, _ = io.WriteString(w, `{"id":159495,"fechaPublicacion":"2026-12-23","idPdfUcm":"OEPM_1","idXmlUcm":"OEPM_2","tomo":1,"idHtmlUcm":"OEPM_3","idTxtUcm":null}`)
	case strings.HasPrefix(r.URL.Path, "/publicacionesBopiTomoYFecha/"):
		_, _ = io.WriteString(w, `{"id":159495,"fechaPublicacion":"2026-12-23","idPdfUcm":"OEPM_1","idXmlUcm":"OEPM_2","tomo":1,"idHtmlUcm":"OEPM_3","idTxtUcm":null}`)
	case r.URL.Path == "/buscarAnotaciones":
		_, _ = io.WriteString(w, `[{"tipoAnotaciones":"Marcas","totales":"4307","id":"9418160","fecha_PUBLICACION":"23/12/2026","num_EXPEDIENTE":"4340028","modalidad":"M","denominaciones_SOLICITUDES":"MARCA \u0085\u202e X","xml_ANOTACION":"<tns:DigitoControl>0</tns:DigitoControl>"}]`)
	case r.URL.Path == "/capitulosTomo1":
		_, _ = io.WriteString(w, `[{"13":"1. MARCAS"}]`)
	case r.URL.Path == "/modalidadesTomo1":
		_, _ = io.WriteString(w, `{"1":"M - Marca"}`)
	case r.URL.Path == "/leyesTomo3":
		_, _ = io.WriteString(w, `{"4":"LEY 20/2003"}`)
	case r.URL.Path == "/capitulosTomo3":
		_, _ = io.WriteString(w, `[{"32":"1. DISEÑO INDUSTRIAL"}]`)
	case r.URL.Path == "/modalidadesTomo3":
		_, _ = io.WriteString(w, `{"20":"D - Dibujos"}`)
	case r.URL.Path == "/capitulosTomo2":
		_, _ = io.WriteString(w, `[{"1":"1. PATENTES"}]`)
	case r.URL.Path == "/modalidadesTomo2":
		_, _ = io.WriteString(w, `{"12":"P - Patentes"}`)
	case r.URL.Path == "/buscarPublicacionesCve/CVE-BOPI-T1-20120402-00020345":
		_, _ = io.WriteString(w, `{"id_PAGINA_CSV":159495}`)
	case r.URL.Path == "/paginascsv/cargar":
		_, _ = io.WriteString(w, `[{"id_PAGINA":"CVE-BOPI-T1-20120402-00020345","id_DOCUMENTO_UCM":"BPI_1","id":"159495"}]`)
	default:
		http.NotFound(w, r)
	}
}

func TestHelpAndVersion(t *testing.T) {
	h, srv := newHarness(t, defaultHandler)
	defer srv.Close()
	if code := h.app.Run(context.Background(), nil); code != ExitOK {
		t.Fatalf("no args exit = %d", code)
	}
	if !strings.Contains(h.stdout.String(), "latest") || !strings.Contains(h.stdout.String(), "Origen de los datos") {
		t.Fatalf("usage missing expected text: %s", h.stdout.String())
	}
	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"help", "search"}); code != ExitOK {
		t.Fatalf("help search exit = %d", code)
	}
	if !strings.Contains(h.stdout.String(), "BusquedaAnotacionBody") {
		t.Fatalf("help search missing payload note: %s", h.stdout.String())
	}
	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"version"}); code != ExitOK {
		t.Fatalf("version exit = %d", code)
	}
	var ver map[string]string
	if err := json.Unmarshal(h.stdout.Bytes(), &ver); err != nil || ver["name"] != "oepm-cli" || ver["version"] != "0.1.0" {
		t.Fatalf("version json = %s err=%v", h.stdout.String(), err)
	}
	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"version", "--human"}); code != ExitOK || h.stdout.String() != "oepm-cli 0.1.0\n" {
		t.Fatalf("version human = %q code=%d", h.stdout.String(), code)
	}
}

func TestLatestJSONAndHuman(t *testing.T) {
	h, srv := newHarness(t, defaultHandler)
	defer srv.Close()
	if code := h.app.Run(context.Background(), []string{"latest", "--tomo", "1"}); code != ExitOK {
		t.Fatalf("latest exit=%d stderr=%s", code, h.stderr.String())
	}
	var out map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &out); err != nil {
		t.Fatalf("latest JSON invalid: %v\n%s", err, h.stdout.String())
	}
	src, _ := out["source"].(map[string]any)
	if src["attribution"] != oepm.AttributionText || src["license"] != oepm.LicenseURL || src["transport"] != oepm.TransportLocalLoopbackOverride {
		t.Fatalf("latest source = %+v", src)
	}
	pub, _ := out["publication"].(map[string]any)
	if pub["fechaPublicacion"] != "2026-12-23" {
		t.Fatalf("latest publication = %+v", pub)
	}

	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"latest", "--tomo", "1", "--human"}); code != ExitOK {
		t.Fatalf("latest human exit=%d stderr=%s", code, h.stderr.String())
	}
	human := h.stdout.String()
	if !strings.Contains(human, "Source: "+oepm.AttributionText) || !strings.Contains(human, "loopback override active") {
		t.Fatalf("human output missing footer/notice: %s", human)
	}
}

func TestDateConvertsISOToOEPMPath(t *testing.T) {
	var pathSeen string
	h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		pathSeen = r.URL.Path
		defaultHandler(w, r)
	})
	defer srv.Close()
	if code := h.app.Run(context.Background(), []string{"date", "--tomo", "1", "--fecha=2026-12-23"}); code != ExitOK {
		t.Fatalf("date exit=%d stderr=%s", code, h.stderr.String())
	}
	if pathSeen != "/publicacionesBopiTomoYFecha/1/23-12-2026" {
		t.Fatalf("path = %q", pathSeen)
	}
	var out map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &out); err != nil {
		t.Fatalf("date JSON invalid: %v", err)
	}
	if out["fecha"] != "2026-12-23" || out["fechaOEPM"] != "23-12-2026" || out["found"] != true {
		t.Fatalf("date output = %+v", out)
	}
}

func TestSearchOutputEscapingAndSanitization(t *testing.T) {
	var body map[string]json.RawMessage
	h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/buscarAnotaciones" {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
		}
		defaultHandler(w, r)
	})
	defer srv.Close()
	if code := h.app.Run(context.Background(), []string{"search", "--tomo", "1", "--text", "marca", "--fin", "2"}); code != ExitOK {
		t.Fatalf("search exit=%d stderr=%s", code, h.stderr.String())
	}
	if len(body) != 29 {
		t.Fatalf("search payload fields = %d, want 29", len(body))
	}
	rawOut := h.stdout.String()
	if strings.ContainsRune(rawOut, '\u0085') || strings.ContainsRune(rawOut, '\u202e') {
		t.Fatalf("JSON output contains raw C1/BiDi rune: %q", rawOut)
	}
	if !strings.Contains(rawOut, `\u0085`) || !strings.Contains(rawOut, `\u202e`) {
		t.Fatalf("JSON output missing escaped control sequence: %q", rawOut)
	}
	var out oepm.SearchResult
	if err := json.Unmarshal(h.stdout.Bytes(), &out); err != nil {
		t.Fatalf("search JSON invalid: %v", err)
	}
	if out.Totales == nil || *out.Totales != 4307 || len(out.Registros) != 1 {
		t.Fatalf("search result = %+v", out)
	}
	if out.Registros[0].DenominacionesSolicitudes == nil || *out.Registros[0].DenominacionesSolicitudes != "MARCA \u0085\u202e X" {
		t.Fatalf("decoded value not preserved verbatim: %+v", out.Registros[0].DenominacionesSolicitudes)
	}

	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"search", "--tomo", "1", "--text", "marca", "--human"}); code != ExitOK {
		t.Fatalf("search human exit=%d stderr=%s", code, h.stderr.String())
	}
	human := h.stdout.String()
	if strings.ContainsRune(human, '\u0085') || strings.ContainsRune(human, '\u202e') {
		t.Fatalf("human output contains raw C1/BiDi: %q", human)
	}
	if !strings.Contains(human, "Source: "+oepm.AttributionText) || !strings.Contains(human, "Totales: 4307") {
		t.Fatalf("human output unexpected: %s", human)
	}
}

func TestCatalogAndCVE(t *testing.T) {
	h, srv := newHarness(t, defaultHandler)
	defer srv.Close()
	if code := h.app.Run(context.Background(), []string{"catalog", "--tomo", "3"}); code != ExitOK {
		t.Fatalf("catalog tomo3 exit=%d stderr=%s", code, h.stderr.String())
	}
	var cat oepm.CatalogResult
	if err := json.Unmarshal(h.stdout.Bytes(), &cat); err != nil || len(cat.Leyes) != 1 || len(cat.Capitulos) != 1 || cat.Capitulos[0].LeyID != "4" {
		t.Fatalf("catalog result = %+v err=%v", cat, err)
	}
	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"cve", "CVE-BOPI-T1-20120402-00020345"}); code != ExitOK {
		t.Fatalf("cve exit=%d stderr=%s", code, h.stderr.String())
	}
	var cve oepm.CVEResult
	if err := json.Unmarshal(h.stdout.Bytes(), &cve); err != nil || len(cve.Paginas) != 1 || cve.CVE != "CVE-BOPI-T1-20120402-00020345" {
		t.Fatalf("cve result = %+v err=%v", cve, err)
	}
	h.stdout.Reset()
	if code := h.app.Run(context.Background(), []string{"cve", "--cve", "CVE-BOPI-T1-20120402-00020345", "--human"}); code != ExitOK {
		t.Fatalf("cve --cve human exit=%d stderr=%s", code, h.stderr.String())
	}
	if !strings.Contains(h.stdout.String(), "CVE-BOPI-T1-20120402-00020345") {
		t.Fatalf("cve human output: %s", h.stdout.String())
	}
}

func TestStrictFlagAndInputValidation(t *testing.T) {
	h, srv := newHarness(t, defaultHandler)
	defer srv.Close()
	cases := []struct {
		name string
		args []string
	}{
		{"repeated scalar", []string{"latest", "--tomo", "1", "--tomo", "2"}},
		{"repeated bool", []string{"latest", "--tomo", "1", "--human", "--human"}},
		{"repeated alias", []string{"latest", "-tomo", "1", "--tomo", "2"}},
		{"missing tomo", []string{"latest"}},
		{"bad tomo zero", []string{"latest", "--tomo", "0"}},
		{"bad tomo leading zero", []string{"latest", "--tomo", "01"}},
		{"empty text", []string{"search", "--tomo", "1", "--text", "   "}},
		{"zero width text", []string{"search", "--tomo", "1", "--text", "\u200b"}},
		{"bidi text", []string{"search", "--tomo", "1", "--text", "marca\u202e"}},
		{"control text", []string{"search", "--tomo", "1", "--text", "a\u0085b"}},
		{"no filter", []string{"search", "--tomo", "1"}},
		{"empty viena item", []string{"search", "--tomo", "1", "--text", "x", "--viena", "01,,02"}},
		{"zero page size", []string{"search", "--tomo", "1", "--text", "x", "--fin", "0"}},
		{"bad orden", []string{"search", "--tomo", "1", "--text", "x", "--orden", "2"}},
		{"bad date", []string{"date", "--tomo", "1", "--fecha", "23-12-2026"}},
		{"invalid calendar date", []string{"date", "--tomo", "1", "--fecha", "2026-02-30"}},
		{"bad cve", []string{"cve", "not-a-cve"}},
		{"cve both", []string{"cve", "CVE-BOPI-T1-20120402-00020345", "--cve", "CVE-BOPI-T1-20120402-00020345"}},
		{"unknown flag", []string{"latest", "--tomo", "1", "--bogus", "x"}},
		{"missing value", []string{"latest", "--tomo"}},
		{"leading dash value", []string{"search", "--tomo", "1", "--text", "-x"}},
		{"timeout zero", []string{"latest", "--tomo", "1", "--timeout", "0s"}},
		{"unknown command", []string{"nope"}},
		{"mcp args", []string{"mcp", "--x"}},
		{"help unknown", []string{"help", "nope"}},
		{"version positional", []string{"version", "extra"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h.stdout.Reset()
			h.stderr.Reset()
			before := h.hits.Load()
			code := h.app.Run(context.Background(), tc.args)
			if code != ExitUsage {
				t.Fatalf("exit=%d, want %d (stderr=%s)", code, ExitUsage, h.stderr.String())
			}
			if h.hits.Load() != before {
				t.Fatalf("invalid input performed network I/O")
			}
			if strings.TrimSpace(h.stderr.String()) == "" {
				t.Fatal("expected error on stderr")
			}
		})
	}
}

func TestExitCodesAndErrorRedaction(t *testing.T) {
	t.Run("not found maps to exit 3", func(t *testing.T) {
		h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
		defer srv.Close()
		code := h.app.Run(context.Background(), []string{"date", "--tomo", "1", "--fecha", "2026-12-23"})
		if code != ExitNotFound {
			t.Fatalf("exit=%d want %d stderr=%s", code, ExitNotFound, h.stderr.String())
		}
		var env cliErrorEnvelope
		if err := json.Unmarshal(h.stderr.Bytes(), &env); err != nil || env.Error.Code != "not_found" {
			t.Fatalf("error envelope = %s err=%v", h.stderr.String(), err)
		}
	})

	t.Run("cve unknown maps to exit 3", func(t *testing.T) {
		h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"bad"}`)
		})
		defer srv.Close()
		code := h.app.Run(context.Background(), []string{"cve", "CVE-BOPI-T1-20120402-00020345"})
		if code != ExitNotFound {
			t.Fatalf("exit=%d want %d stderr=%s", code, ExitNotFound, h.stderr.String())
		}
	})

	t.Run("rate limit maps to exit 1 with hint", func(t *testing.T) {
		h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		defer srv.Close()
		code := h.app.Run(context.Background(), []string{"latest", "--tomo", "1"})
		if code != ExitUpstream {
			t.Fatalf("exit=%d want %d", code, ExitUpstream)
		}
		var env cliErrorEnvelope
		if err := json.Unmarshal(h.stderr.Bytes(), &env); err != nil || env.Error.Code != "rate_limited" || env.Error.RetryAfter != "3" || env.Error.StatusCode != 429 {
			t.Fatalf("error envelope = %s", h.stderr.String())
		}
		if strings.Contains(h.stderr.String(), srv.URL) {
			t.Fatalf("error leaked upstream URL: %s", h.stderr.String())
		}
	})

	t.Run("human error sanitized", func(t *testing.T) {
		h, srv := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		defer srv.Close()
		code := h.app.Run(context.Background(), []string{"latest", "--tomo", "1", "--human"})
		if code != ExitUpstream {
			t.Fatalf("exit=%d", code)
		}
		if !strings.HasPrefix(h.stderr.String(), "Error: ") {
			t.Fatalf("human error = %q", h.stderr.String())
		}
	})
}
