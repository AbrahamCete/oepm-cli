package oepm

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newLoopbackClient(t *testing.T, srv *httptest.Server, opts ...ClientOption) *Client {
	t.Helper()
	all := append([]ClientOption{WithBaseURL(srv.URL), WithRetryDelay(0)}, opts...)
	return NewClient(all...)
}

func TestDateConversionAndValidation(t *testing.T) {
	got, err := FormatOEPMDate("2026-12-23")
	if err != nil || got != "23-12-2026" {
		t.Fatalf("FormatOEPMDate = %q, %v", got, err)
	}
	for _, bad := range []string{"2026-2-3", "23-12-2026", "2026-02-30", "2026-13-01", "", "2026-12-23\n", "2026-12-23\u202e"} {
		if _, err := ValidateISODate(bad); err == nil {
			t.Fatalf("ValidateISODate(%q) expected error", bad)
		}
	}
	var valErr *ValidationError
	if _, err := FormatOEPMDate("bad"); !errors.As(err, &valErr) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
}

func TestValidateLoopbackBaseURL(t *testing.T) {
	good := map[string]string{
		"http://localhost:8080":  "http://localhost:8080",
		"http://LOCALHOST:8080/": "http://localhost:8080",
		"HTTP://LocalHost:1234":  "http://localhost:1234",
		"http://127.0.0.1:9999":  "http://127.0.0.1:9999",
		"http://[::1]:9999":      "http://[::1]:9999",
		"http://localhost":       "http://localhost",
	}
	for in, want := range good {
		got, err := ValidateLoopbackBaseURL(in)
		if err != nil || got != want {
			t.Fatalf("ValidateLoopbackBaseURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "   ", "http://example.com", "http://10.0.0.1:8080", "http://localhost.evil.com",
		"http://user:pass@localhost:8080", "http://localhost:8080/path", "http://localhost:8080?x=1",
		"http://localhost:8080#frag", "ftp://localhost:8080", "http://localhost:", "http://[::1",
		"http://localhost\u202e:8080", "http://127.0.0.1:0", "http://127.0.0.1:70000",
	}
	for _, in := range bad {
		if _, err := ValidateLoopbackBaseURL(in); err == nil {
			t.Fatalf("ValidateLoopbackBaseURL(%q) expected error", in)
		}
	}
}

func TestLatestAndByDate(t *testing.T) {
	var seenUA, seenPath, seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		seenPath = r.URL.EscapedPath()
		seenQuery = r.URL.RawQuery
		switch {
		case r.URL.Path == "/ultimasPublicaciones":
			_, _ = io.WriteString(w, `{"id":159495,"fechaPublicacion":"2026-12-23","idPdfUcm":"OEPM_1","idXmlUcm":"OEPM_2","tomo":1,"idHtmlUcm":"OEPM_3","idTxtUcm":null}`)
		case strings.HasPrefix(r.URL.Path, "/publicacionesBopiTomoYFecha/1/23-12-2026"):
			_, _ = io.WriteString(w, `{"id":null,"fechaPublicacion":null,"idPdfUcm":"OEPM_1","idXmlUcm":"OEPM_2","tomo":1,"idHtmlUcm":"OEPM_3","idTxtUcm":null}`)
		case strings.HasPrefix(r.URL.Path, "/publicacionesBopiTomoYFecha/1/24-12-2026"):
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)

	latest, err := c.Latest(context.Background(), 1)
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if seenUA != UserAgent {
		t.Fatalf("User-Agent = %q, want %q", seenUA, UserAgent)
	}
	if seenQuery != "tomo=1" {
		t.Fatalf("query = %q", seenQuery)
	}
	if latest.Publication.ID == nil || *latest.Publication.ID != 159495 || latest.Source.Transport != TransportLocalLoopbackOverride {
		t.Fatalf("unexpected latest: %+v", latest)
	}
	if latest.Publication.IDTxtUcm != nil {
		t.Fatalf("expected null idTxtUcm preserved as nil")
	}
	if latest.Source.Attribution != AttributionText {
		t.Fatalf("attribution = %q", latest.Source.Attribution)
	}

	byDate, err := c.ByDate(context.Background(), 1, "2026-12-23")
	if err != nil {
		t.Fatalf("ByDate: %v", err)
	}
	if seenPath != "/publicacionesBopiTomoYFecha/1/23-12-2026" {
		t.Fatalf("path = %q", seenPath)
	}
	if !byDate.Found || byDate.FechaOEPM != "23-12-2026" || byDate.Publication == nil || byDate.Publication.ID != nil {
		t.Fatalf("unexpected byDate: %+v", byDate)
	}

	_, err = c.ByDate(context.Background(), 1, "2026-12-24")
	wantErrorKind(t, err, "notfound")
}

func TestSearchCompleteBodyAndTotals(t *testing.T) {
	var bodyJSON map[string]json.RawMessage
	var querySeen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/buscarAnotaciones" {
			http.NotFound(w, r)
			return
		}
		querySeen = r.URL.RawQuery
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("Content-Type = %q", r.Header.Get("Content-Type"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &bodyJSON); err != nil {
			t.Errorf("request body not JSON: %v", err)
		}
		_, _ = io.WriteString(w, `[{"tipoAnotaciones":"Marcas","totales":"4307","id":"9418160","id_TIPO_ANOTACION":null,"nombre_SOLICITANTE":null,"nombre_TITULAR":null,"nombre_RECURRENTE":null,"tomo":"1","id_PAGINA_CSV":"2423421","persona":null,"ipc":null,"nombre_REPRESENTANTE":null,"ci_SOLICITUDES":null,"ci_CONCESIONES":null,"ci_FIGURATIVOS":null,"denominaciones_SOLICITUDES":"MARCA X","numero_PUBLICACION":null,"ci_LOCARNO":null,"fecha_PUBLICACION":"23/12/2026","num_EXPEDIENTE":"4340028","modalidad":"M","xml_ANOTACION":"<tns:DigitoControl>0</tns:DigitoControl>"}]`)
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)

	res, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Texto: "marca", Fin: 5, Orden: 0})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(bodyJSON) != 29 {
		t.Fatalf("BusquedaAnotacionBody sent %d fields, want 29 (complete schema)", len(bodyJSON))
	}
	for _, field := range []string{
		"tomo", "textoBusqueda", "numeroSolicitud", "fechaPublicacionDesde", "fechaPublicacionHasta",
		"solicitanteTitular", "agenteRepresentante", "codigoAgente", "recurrente", "denominacion",
		"denominacionTexto", "numeroPrioridad", "productosServicios", "clasificacionNiza",
		"elementoFigurativo", "clasificacionViena", "selectedModalidadId", "selectedCapituloId",
		"selectedSubcapituloId", "selectedApartadoId", "selectedSubapartadoId", "selectedLeyId",
		"numeroPublicacion", "inventor", "fechaPrioridad", "clasificacionCIP", "disenador",
		"clasificacionLocarno", "selectedsubCapituloId",
	} {
		if _, ok := bodyJSON[field]; !ok {
			t.Fatalf("request body missing schema field %q", field)
		}
	}
	if string(bodyJSON["clasificacionViena"]) != "[]" {
		t.Fatalf("clasificacionViena = %s, want []", bodyJSON["clasificacionViena"])
	}
	if string(bodyJSON["textoBusqueda"]) != `"marca"` || string(bodyJSON["tomo"]) != `"1"` {
		t.Fatalf("unexpected payload values: %s %s", bodyJSON["textoBusqueda"], bodyJSON["tomo"])
	}
	if querySeen != "columna=fecha_PUBLICACION&fin=5&inicio=0&orden=0" {
		t.Fatalf("query = %q", querySeen)
	}
	if res.Totales == nil || *res.Totales != 4307 || res.Devueltos != 1 {
		t.Fatalf("unexpected totals/result: %+v", res)
	}
	if res.Registros[0].XmlAnotacion == nil || *res.Registros[0].XmlAnotacion != "<tns:DigitoControl>0</tns:DigitoControl>" {
		t.Fatalf("xml not preserved verbatim: %+v", res.Registros[0].XmlAnotacion)
	}
	if res.Registros[0].IDTipoAnotacion != nil {
		t.Fatalf("expected null field preserved as nil")
	}
}

func TestSearchTotalsOmittedWhenAbsent(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"empty array", `[]`},
		{"null totals", `[{"totales":null,"id":"1"}]`},
		{"missing totals", `[{"id":"1"}]`},
		{"non-numeric totals", `[{"totales":"abc","id":"1"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := newLoopbackClient(t, srv)
			res, err := c.Search(context.Background(), SearchFilters{Tomo: 2, Texto: "x", Fin: 1})
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if res.Totales != nil {
				t.Fatalf("totales = %d, want nil", *res.Totales)
			}
			raw, _ := json.Marshal(res)
			if strings.Contains(string(raw), `"totales"`) {
				t.Fatalf("encoded JSON must omit nil totales: %s", raw)
			}
		})
	}
}

func TestCatalogAllTomos(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch r.URL.Path {
		case "/capitulosTomo1":
			_, _ = io.WriteString(w, `[{"13":"1. MARCAS"},{"14":"2. NOMBRES COMERCIALES"}]`)
		case "/modalidadesTomo1":
			_, _ = io.WriteString(w, `{"1":"M - Marca","2":"N - Nombre comercial"}`)
		case "/capitulosTomo2":
			_, _ = io.WriteString(w, `[{"value":"1. PATENTES","key":1}]`)
		case "/modalidadesTomo2":
			_, _ = io.WriteString(w, `{"12":"P - Patentes"}`)
		case "/leyesTomo3":
			_, _ = io.WriteString(w, `{"4":"LEY 20/2003","5":"ARREGLO DE LA HAYA"}`)
		case "/capitulosTomo3":
			switch r.URL.Query().Get("leyId") {
			case "4":
				_, _ = io.WriteString(w, `[{"32":"1. DISEÑO INDUSTRIAL"}]`)
			case "5":
				_, _ = io.WriteString(w, `[{"40":"1. REGISTRO INTERNACIONAL"}]`)
			default:
				http.Error(w, "bad leyId", http.StatusBadRequest)
			}
		case "/modalidadesTomo3":
			_, _ = io.WriteString(w, `{"20":"D - Dibujos y Diseños Industriales"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)

	r1, err := c.Catalog(context.Background(), 1)
	if err != nil || len(r1.Capitulos) != 2 || len(r1.Modalidades) != 2 || r1.Capitulos[0].ID != "13" {
		t.Fatalf("tomo1 catalog: %+v err=%v", r1, err)
	}
	r2, err := c.Catalog(context.Background(), 2)
	if err != nil || len(r2.Capitulos) != 1 || r2.Capitulos[0].ID != "1" || r2.Capitulos[0].Label != "1. PATENTES" {
		t.Fatalf("tomo2 catalog: %+v err=%v", r2, err)
	}
	r3, err := c.Catalog(context.Background(), 3)
	if err != nil {
		t.Fatalf("tomo3 catalog: %v", err)
	}
	if len(r3.Leyes) != 2 || len(r3.Capitulos) != 2 || r3.Capitulos[0].LeyID != "4" || r3.Capitulos[1].LeyID != "5" || len(r3.Modalidades) != 1 {
		t.Fatalf("tomo3 catalog unexpected: %+v", r3)
	}
	foundLeyQuery := false
	for _, p := range paths {
		if strings.Contains(p, "/capitulosTomo3?leyId=5") {
			foundLeyQuery = true
		}
	}
	if !foundLeyQuery {
		t.Fatalf("expected capitulosTomo3?leyId=5 request, got %v", paths)
	}
}

func TestCVEAndPDFInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/buscarPublicacionesCve/CVE-BOPI-T1-20120402-00020345":
			_, _ = io.WriteString(w, `{"id_PAGINA_CSV":159495}`)
		case r.URL.Path == "/predicar":
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/buscarPublicacionesCve/"):
			// The live API answers 200 with a blank id for an unknown CVE.
			_, _ = io.WriteString(w, `{"id_PAGINA_CSV":""}`)
		case r.URL.Path == "/paginascsv/cargar":
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"pagina_CVE":"CVE-BOPI-T1-20120402-00020345"`) {
				t.Errorf("unexpected payload: %s", raw)
			}
			_, _ = io.WriteString(w, `[{"id_PAGINA":"CVE-BOPI-T1-20120402-00020345","id_DOCUMENTO_UCM":"BPI_243120","id":"159495"}]`)
		case r.URL.Path == "/visorPdfInfo":
			if r.URL.Query().Get("id") == "159495" {
				_, _ = io.WriteString(w, "CVE-BOPI-T1-20120402-00020345")
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)
	res, err := c.CVE(context.Background(), "CVE-BOPI-T1-20120402-00020345")
	if err != nil {
		t.Fatalf("CVE: %v", err)
	}
	if len(res.Paginas) != 1 || res.Paginas[0].IDPagina == nil || *res.Paginas[0].IDPagina != "CVE-BOPI-T1-20120402-00020345" {
		t.Fatalf("unexpected CVE result: %+v", res)
	}
	if !strings.Contains(string(res.Publicacion), "159495") {
		t.Fatalf("publication raw not preserved: %s", res.Publicacion)
	}
	info, err := c.PDFInfo(context.Background(), 159495)
	if err != nil || info != "CVE-BOPI-T1-20120402-00020345" {
		t.Fatalf("PDFInfo = %q, %v", info, err)
	}
	if _, err := c.CVE(context.Background(), "CVE-BOPI-T2-20200101-00000001"); err == nil {
		t.Fatal("expected error for unknown CVE")
	} else {
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("expected NotFoundError, got %T %v", err, err)
		}
	}
}

func TestRetriesAndFailClosedStatuses(t *testing.T) {
	for _, code := range []int{403, 429, 404, 500, 502, 504} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(code)
			}))
			defer srv.Close()
			c := newLoopbackClient(t, srv)
			_, err := c.Latest(context.Background(), 1)
			if err == nil {
				t.Fatalf("expected error for HTTP %d", code)
			}
			if hits.Load() != 1 {
				t.Fatalf("expected 0 retries (1 hit), got %d hits", hits.Load())
			}
		})
	}

	t.Run("503 valid retry-after retries once", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `{"id":1,"fechaPublicacion":"2026-12-23","idPdfUcm":"a","idXmlUcm":"b","tomo":1,"idHtmlUcm":"c","idTxtUcm":null}`)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err != nil {
			t.Fatalf("Latest after 503 retry: %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2", hits.Load())
		}
	})

	t.Run("503 valid retry-after for read-only POST", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Texto: "x", Fin: 1}); err != nil {
			t.Fatalf("Search after 503 retry: %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2", hits.Load())
		}
	})

	badRetryAfter := []struct {
		name   string
		values []string
	}{
		{"blank", []string{""}},
		{"conflicting", []string{"1", "2"}},
		{"over 5s", []string{"6"}},
		{"int64 overflow", []string{"999999999999999999999999"}},
		{"negative", []string{"-1"}},
		{"non-numeric", []string{"soon"}},
		{"control", []string{"1\u202e"}},
	}
	for _, tc := range badRetryAfter {
		t.Run("503 fail closed "+tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				for _, v := range tc.values {
					w.Header().Add("Retry-After", v)
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer srv.Close()
			c := newLoopbackClient(t, srv)
			if _, err := c.Latest(context.Background(), 1); err == nil {
				t.Fatal("expected error")
			}
			if hits.Load() != 1 {
				t.Fatalf("expected no retry (1 hit), got %d", hits.Load())
			}
		})
	}

	t.Run("503 absent retry-after retries with default delay", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, liveLatestJSON)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err != nil {
			t.Fatalf("Latest: %v", err)
		}
		if hits.Load() != 2 {
			t.Fatalf("hits = %d, want 2", hits.Load())
		}
	})
}

func TestNoRetryOnNetworkTLSOrGzip(t *testing.T) {
	t.Run("GET does not retry network errors", func(t *testing.T) {
		var calls atomic.Int32
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				return nil, &netOpError{}
			}
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(liveLatestJSON)),
				Request:    r,
			}, nil
		})}
		c := NewClient(WithBaseURL("http://127.0.0.1:1"), WithHTTPClient(hc), WithRetryDelay(0))
		if _, err := c.Latest(context.Background(), 1); err == nil {
			t.Fatal("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("GET network error retried: calls = %d", calls.Load())
		}
	})

	t.Run("POST does not retry network errors", func(t *testing.T) {
		var calls atomic.Int32
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, &netOpError{}
		})}
		c := NewClient(WithBaseURL("http://127.0.0.1:1"), WithHTTPClient(hc), WithRetryDelay(0))
		_, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Texto: "x", Fin: 1})
		if err == nil {
			t.Fatal("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("POST network error retried: calls=%d", calls.Load())
		}
	})

	t.Run("TLS error not retried", func(t *testing.T) {
		var calls atomic.Int32
		hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, x509.UnknownAuthorityError{}
		})}
		c := NewClient(WithBaseURL("http://127.0.0.1:1"), WithHTTPClient(hc), WithRetryDelay(0))
		if _, err := c.Latest(context.Background(), 1); err == nil {
			t.Fatal("expected TLS error")
		}
		if calls.Load() != 1 {
			t.Fatalf("TLS error retried: calls=%d", calls.Load())
		}
	})

	t.Run("gzip decompression error not retried", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "not-gzip")
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err == nil {
			t.Fatal("expected gzip error")
		}
		if hits.Load() != 1 {
			t.Fatalf("gzip error retried: hits=%d", hits.Load())
		}
	})
}

type netOpError struct{}

func (e *netOpError) Error() string   { return "transient network failure" }
func (e *netOpError) Timeout() bool   { return false }
func (e *netOpError) Temporary() bool { return true }

func TestRedirectGuard(t *testing.T) {
	t.Run("cross-origin blocked", func(t *testing.T) {
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, liveLatestJSON)
		}))
		defer other.Close()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/ultimasPublicaciones?tomo=1", http.StatusFound)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "cross-origin") {
			t.Fatal("expected cross-origin redirect block")
		}
	})

	t.Run("path change blocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ultimasPublicaciones" {
				http.Redirect(w, r, "/other?tomo=1", http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, liveLatestJSON)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "API route") {
			t.Fatal("expected path-changing redirect block")
		}
	})

	t.Run("query change blocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("tomo") == "2" {
				http.Redirect(w, r, "/ultimasPublicaciones?tomo=1", http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, strings.Replace(liveLatestJSON, `"tomo":1`, `"tomo":2`, 1))
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 2); err == nil || !strings.Contains(err.Error(), "query parameters") {
			t.Fatal("expected query-changing redirect block")
		}
	})
}

func TestBodyCapAndJSONValidation(t *testing.T) {
	t.Run("content length over 16MiB rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "16777217")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		c := newLoopbackClient(t, srv)
		if _, err := c.Latest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "safety limit") {
			t.Fatalf("expected safety limit error, got %v", err)
		}
	})

	badBodies := []struct {
		name string
		body string
	}{
		{"duplicate key", `{"id":1,"id":2,"tomo":1}`},
		{"unpaired surrogate", `{"id":1,"fechaPublicacion":"\ud800","tomo":1}`},
		{"case variant reserved", `{"ID":1,"tomo":1}`},
		{"depth exceeded", strings.Repeat(`{"a":`, 40) + `1` + strings.Repeat(`}`, 40)},
		{"trailing garbage", liveLatestJSON + ` x`},
	}
	for _, tc := range badBodies {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := newLoopbackClient(t, srv)
			if _, err := c.Latest(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "JSON safety validation") {
				t.Fatalf("expected JSON safety error for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestLoopbackProxyDisabledAndMixedCaseLocalhost(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"fechaPublicacion":"2026-12-23","idPdfUcm":"a","idXmlUcm":"b","tomo":1,"idHtmlUcm":"c","idTxtUcm":null}`)
	}))
	defer srv.Close()

	// Mixed-case LOCALHOST must still canonicalize and dial through the loopback dialer.
	mixed := strings.Replace(srv.URL, "127.0.0.1", "LOCALHOST", 1)
	c := NewClient(WithBaseURL(mixed), WithRetryDelay(0))
	if !c.Loopback() {
		t.Fatal("expected Loopback() true")
	}
	if _, err := c.Latest(context.Background(), 1); err != nil {
		t.Fatalf("Latest via LOCALHOST: %v", err)
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("proxy was used %d times", proxyHits.Load())
	}
}

func TestValidationFilters(t *testing.T) {
	base := SearchFilters{Tomo: 1, Texto: "marca", Fin: 1}
	if err := ValidateSearchFilters(base); err != nil {
		t.Fatalf("valid filter rejected: %v", err)
	}
	bad := []SearchFilters{
		{Tomo: 0, Texto: "x", Fin: 1},
		{Tomo: 4, Texto: "x", Fin: 1},
		{Tomo: 1, Texto: "   ", Fin: 1},
		{Tomo: 1, Texto: "\u200b", Fin: 1},
		{Tomo: 1, Texto: "x\u202e", Fin: 1},
		{Tomo: 1, Fin: 1},
		{Tomo: 1, Texto: "x", Inicio: -1, Fin: 2},
		{Tomo: 1, Texto: "x", Fin: 0},
		{Tomo: 1, Texto: "x", Fin: 201},
		{Tomo: 1, Texto: "x", Fin: 1, Orden: 2},
		{Tomo: 1, Viena: []string{""}, Fin: 1},
	}
	for i, f := range bad {
		if err := ValidateSearchFilters(f); err == nil {
			t.Fatalf("bad filter %d accepted: %+v", i, f)
		}
	}
	if err := ValidateCVE("CVE-BOPI-T1-20120402-00020345"); err != nil {
		t.Fatalf("valid CVE rejected: %v", err)
	}
	for _, cve := range []string{"", "CVE-X", "CVE-BOPI-T4-20120402-00020345", "CVE-BOPI-T1-20120402-00020345\n"} {
		if err := ValidateCVE(cve); err == nil {
			t.Fatalf("bad CVE %q accepted", cve)
		}
	}
}

func TestParseRetryAfterInt64Overflow(t *testing.T) {
	// 9223372036854775807 * time.Second would overflow time.Duration; must fail closed.
	_, wait, ok, present := parseRetryAfterHeaders([]string{"9223372036854775807"}, time.Unix(0, 0))
	if ok || wait >= 0 || !present {
		t.Fatalf("overflow Retry-After accepted: ok=%v wait=%v present=%v", ok, wait, present)
	}
	_, wait, ok, present = parseRetryAfterHeaders([]string{"5"}, time.Unix(0, 0))
	if !ok || !present || wait != 5*time.Second {
		t.Fatalf("valid Retry-After 5 rejected: ok=%v wait=%v present=%v", ok, wait, present)
	}
	_, _, ok, present = parseRetryAfterHeaders([]string{"1", "1"}, time.Unix(0, 0))
	if !ok || !present {
		t.Fatal("identical duplicate Retry-After values should be accepted")
	}
}
