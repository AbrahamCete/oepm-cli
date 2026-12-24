package oepm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// The fixtures in this file mirror payloads captured from the live OEPM API.

const (
	liveCVE        = "CVE-BOPI-T1-20120402-00020345"
	liveLatestJSON = `{"id":159495,"fechaPublicacion":"2026-12-23","idPdfUcm":"OEPM_68009713","idXmlUcm":"OEPM_68009715","tomo":1,"idHtmlUcm":"OEPM_68009716","idTxtUcm":null}`
	// publicacionesBopiTomoYFecha always returns null id and fechaPublicacion.
	liveByDateJSON = `{"id":null,"fechaPublicacion":null,"idPdfUcm":"OEPM_68009713","idXmlUcm":"OEPM_68009715","tomo":1,"idHtmlUcm":"OEPM_68009716","idTxtUcm":null}`
)

func staticClient(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newLoopbackClient(t, srv)
}

func wantErrorKind(t *testing.T, err error, kind string) {
	t.Helper()
	var (
		val *ValidationError
		nf  *NotFoundError
		up  *UpstreamError
	)
	got := fmt.Sprintf("%T", err)
	switch {
	case err == nil:
		got = "none"
	case errors.As(err, &val):
		got = "validation"
	case errors.As(err, &nf):
		got = "notfound"
	case errors.As(err, &up):
		got = "upstream"
	}
	if got != kind {
		t.Fatalf("error kind = %s (%v), want %s", got, err, kind)
	}
}

func TestSearchBodyUsesFieldsHonouredByOEPM(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)

	if _, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Denominacion: "ZARA", Fin: 2}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if body["denominacion"] != "Contenga" || body["denominacionTexto"] != "ZARA" {
		t.Fatalf("denominacion operator/text = %v / %v, want Contenga / ZARA", body["denominacion"], body["denominacionTexto"])
	}

	if _, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Capitulo: "13", Subcapitulo: "36", Fin: 2}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if body["selectedCapituloId"] != "13" || body["selectedsubCapituloId"] != "36" || body["selectedSubcapituloId"] != "" {
		t.Fatalf("subchapter fields = %v / %v / %v", body["selectedCapituloId"], body["selectedsubCapituloId"], body["selectedSubcapituloId"])
	}
	if body["denominacion"] != "" {
		t.Fatalf("operator sent without a denomination: %v", body["denominacion"])
	}
}

func TestSearchPagesAreDisjointOffsetAndPageSize(t *testing.T) {
	const total = 450
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Live semantics: inicio is an offset and fin is a row count.
		offset, _ := strconv.Atoi(r.URL.Query().Get("inicio"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("fin"))
		rows := []string{}
		for i := offset; i < offset+limit && i < total; i++ {
			rows = append(rows, fmt.Sprintf(`{"id":"%d","tomo":"1","totales":"%d"}`, i, total))
		}
		_, _ = io.WriteString(w, "["+strings.Join(rows, ",")+"]")
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)

	seen := map[string]bool{}
	for offset := 0; offset < total; offset += 200 {
		res, err := c.Search(context.Background(), SearchFilters{Tomo: 1, Texto: "marca", Inicio: offset, Fin: 200})
		if err != nil {
			t.Fatalf("page at offset %d: %v", offset, err)
		}
		for _, r := range res.Registros {
			if seen[*r.ID] {
				t.Fatalf("row %s returned on two pages", *r.ID)
			}
			seen[*r.ID] = true
		}
	}
	if len(seen) != total {
		t.Fatalf("paged rows = %d, want %d", len(seen), total)
	}

	tests := []struct {
		name        string
		inicio, fin int
		ok          bool
	}{
		{"page size below offset", 40, 20, true},
		{"offset beyond 200", 4300, 20, true},
		{"minimum page", 0, 1, true},
		{"maximum page", 0, 200, true},
		{"zero page size", 0, 0, false},
		{"page size too large", 0, 201, false},
		{"negative offset", -1, 20, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSearchFilters(SearchFilters{Tomo: 1, Texto: "x", Inicio: tt.inicio, Fin: tt.fin})
			if (err == nil) != tt.ok {
				t.Fatalf("inicio=%d fin=%d err=%v, want ok=%v", tt.inicio, tt.fin, err, tt.ok)
			}
		})
	}
}

func TestSearchFiltersPerTomo(t *testing.T) {
	filters := []struct {
		name  string
		apply func(*SearchFilters)
		tomos string
	}{
		{"denominacion", func(f *SearchFilters) { f.Denominacion = "x" }, "1"},
		{"niza", func(f *SearchFilters) { f.Niza = "25" }, "1"},
		{"viena", func(f *SearchFilters) { f.Viena = []string{"260101"} }, "1"},
		{"inventor", func(f *SearchFilters) { f.Inventor = "x" }, "2"},
		{"cip", func(f *SearchFilters) { f.CIP = "B62K" }, "2"},
		{"titular", func(f *SearchFilters) { f.Titular = "x" }, "123"},
		{"numero-solicitud", func(f *SearchFilters) { f.NumeroSolicitud = "1" }, "123"},
		{"modalidad", func(f *SearchFilters) { f.Modalidad = "1" }, "123"},
		{"capitulo", func(f *SearchFilters) { f.Capitulo = "1" }, "123"},
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	c := newLoopbackClient(t, srv)
	for _, flt := range filters {
		for tomo := 1; tomo <= 3; tomo++ {
			t.Run(fmt.Sprintf("%s tomo %d", flt.name, tomo), func(t *testing.T) {
				f := SearchFilters{Tomo: tomo, Texto: "marca", Fin: 1}
				flt.apply(&f)
				before := hits.Load()
				_, err := c.Search(context.Background(), f)
				if strings.Contains(flt.tomos, strconv.Itoa(tomo)) {
					if err != nil {
						t.Fatalf("supported filter rejected: %v", err)
					}
					return
				}
				wantErrorKind(t, err, "validation")
				if !strings.Contains(err.Error(), flt.name) {
					t.Fatalf("message does not name the filter: %v", err)
				}
				if hits.Load() != before {
					t.Fatal("rejected filter reached the network")
				}
			})
		}
	}
	t.Run("subcapitulo requires capitulo", func(t *testing.T) {
		wantErrorKind(t, ValidateSearchFilters(SearchFilters{Tomo: 1, Texto: "x", Subcapitulo: "36", Fin: 1}), "validation")
	})
}

func TestCVEVerification(t *testing.T) {
	const page = `[{"id_PAGINA":"` + liveCVE + `","id_DOCUMENTO_UCM":"BPI_243120","id":"159495"}]`
	tests := []struct {
		name       string
		status     int
		pub, pages string
		want       string
	}{
		{"known", 200, `{"id_PAGINA_CSV":159495}`, page, "none"},
		{"unknown as returned live", 200, `{"id_PAGINA_CSV":""}`, `[]`, "notfound"},
		{"blank id", 200, `{"id_PAGINA_CSV":"  "}`, page, "notfound"},
		{"null id", 200, `{"id_PAGINA_CSV":null}`, page, "notfound"},
		{"empty object", 200, `{}`, page, "notfound"},
		{"empty page list", 200, `{"id_PAGINA_CSV":159495}`, `[]`, "notfound"},
		{"http 400", 400, `{"message":"error"}`, page, "notfound"},
		{"error object", 200, `{"error":"boom"}`, page, "upstream"},
		{"non-scalar id", 200, `{"id_PAGINA_CSV":[]}`, page, "upstream"},
		{"other page", 200, `{"id_PAGINA_CSV":1}`, `[{"id_PAGINA":"CVE-BOPI-T1-20120402-00000001","id":"1"}]`, "upstream"},
		{"null page", 200, `{"id_PAGINA_CSV":1}`, `[null]`, "upstream"},
		{"null page list", 200, `{"id_PAGINA_CSV":1}`, `null`, "upstream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/paginascsv/cargar" {
					_, _ = io.WriteString(w, tt.pages)
					return
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.pub)
			}))
			defer srv.Close()
			res, err := newLoopbackClient(t, srv).CVE(context.Background(), liveCVE)
			wantErrorKind(t, err, tt.want)
			if err == nil && (len(res.Paginas) != 1 || *res.Paginas[0].IDPagina != liveCVE) {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}

func TestPublicationObjectsAreChecked(t *testing.T) {
	latest := []struct{ name, body, want string }{
		{"live payload", liveLatestJSON, "none"},
		{"null", `null`, "upstream"},
		{"empty object", `{}`, "upstream"},
		{"error object", `{"error":"boom"}`, "upstream"},
		{"array", `[]`, "upstream"},
		{"other tomo", strings.Replace(liveLatestJSON, `"tomo":1`, `"tomo":3`, 1), "upstream"},
		{"missing id", strings.Replace(liveLatestJSON, `"id":159495`, `"id":null`, 1), "upstream"},
		{"missing date", strings.Replace(liveLatestJSON, `"2026-12-23"`, `null`, 1), "upstream"},
		{"bad date", strings.Replace(liveLatestJSON, `2026-12-23`, `soon`, 1), "upstream"},
	}
	for _, tt := range latest {
		t.Run("latest "+tt.name, func(t *testing.T) {
			_, err := staticClient(t, 200, tt.body).Latest(context.Background(), 1)
			wantErrorKind(t, err, tt.want)
		})
	}
	byDate := []struct{ name, body, want string }{
		{"live payload with null id and date", liveByDateJSON, "none"},
		{"populated payload", liveLatestJSON, "none"},
		{"non-publication day", ``, "notfound"},
		{"null", `null`, "notfound"},
		{"empty object", `{}`, "upstream"},
		{"error object", `{"error":"boom"}`, "upstream"},
		{"other tomo", strings.Replace(liveByDateJSON, `"tomo":1`, `"tomo":3`, 1), "upstream"},
		{"other date", strings.Replace(liveLatestJSON, `2026-12-23`, `2020-01-01`, 1), "upstream"},
		{"no documents", `{"id":null,"fechaPublicacion":null,"idPdfUcm":null,"idXmlUcm":"","tomo":1}`, "upstream"},
	}
	for _, tt := range byDate {
		t.Run("by date "+tt.name, func(t *testing.T) {
			res, err := staticClient(t, 200, tt.body).ByDate(context.Background(), 1, "2026-12-23")
			wantErrorKind(t, err, tt.want)
			if err == nil && (!res.Found || res.Publication == nil) {
				t.Fatalf("unexpected result: %+v", res)
			}
		})
	}
}

func TestSearchRecordsAreChecked(t *testing.T) {
	total := func(n int) *int { return &n }
	tests := []struct {
		name, body, want string
		totales          *int
	}{
		{"consistent totals", `[{"id":"1","tomo":"1","totales":"9"},{"id":"2","tomo":"1","totales":"9"}]`, "none", total(9)},
		{"no results", `[]`, "none", nil},
		{"negative total omitted", `[{"id":"1","totales":"-5"}]`, "none", nil},
		{"conflicting totals omitted", `[{"id":"1","totales":"3"},{"id":"2","totales":"9"}]`, "none", nil},
		{"total below returned rows omitted", `[{"id":"1","totales":"1"},{"id":"2","totales":"1"}]`, "none", nil},
		{"null root", `null`, "upstream", nil},
		{"object root", `{}`, "upstream", nil},
		{"null record", `[null]`, "upstream", nil},
		{"error record", `[{"error":"x"}]`, "upstream", nil},
		{"blank id", `[{"id":" "}]`, "upstream", nil},
		{"other tomo", `[{"id":"1","tomo":"3"}]`, "upstream", nil},
		{"unicode case-fold variant", `[{"id":"1","totales":"3","totale\u017f":"0"}]`, "upstream", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := staticClient(t, 200, tt.body).Search(context.Background(), SearchFilters{Tomo: 1, Texto: "x", Fin: 5})
			wantErrorKind(t, err, tt.want)
			if err != nil {
				return
			}
			if (res.Totales == nil) != (tt.totales == nil) || (tt.totales != nil && *res.Totales != *tt.totales) {
				t.Fatalf("totales = %v, want %v", res.Totales, tt.totales)
			}
		})
	}
}

func TestHTTP404IsNotFoundOnlyForLookups(t *testing.T) {
	c := staticClient(t, 404, ``)
	ctx := context.Background()
	tests := []struct {
		name string
		call func() error
		want string
	}{
		{"by date", func() error { _, err := c.ByDate(ctx, 1, "2026-12-23"); return err }, "notfound"},
		{"cve", func() error { _, err := c.CVE(ctx, liveCVE); return err }, "notfound"},
		{"latest", func() error { _, err := c.Latest(ctx, 1); return err }, "upstream"},
		{"search", func() error { _, err := c.Search(ctx, SearchFilters{Tomo: 1, Texto: "x", Fin: 1}); return err }, "upstream"},
		{"catalog", func() error { _, err := c.Catalog(ctx, 1); return err }, "upstream"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErrorKind(t, tt.call(), tt.want) })
	}
}

func TestPOSTRedirectMustPreserveMethod(t *testing.T) {
	for _, tt := range []struct {
		status int
		want   string
	}{{301, "upstream"}, {302, "upstream"}, {303, "upstream"}, {307, "none"}, {308, "none"}} {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			var posts, gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					gets.Add(1)
				} else if posts.Add(1) == 1 {
					w.Header().Set("Location", r.URL.RequestURI())
					w.WriteHeader(tt.status)
					return
				}
				_, _ = io.WriteString(w, `[]`)
			}))
			defer srv.Close()
			_, err := newLoopbackClient(t, srv).Search(context.Background(), SearchFilters{Tomo: 1, Texto: "x", Fin: 1})
			wantErrorKind(t, err, tt.want)
			if gets.Load() != 0 {
				t.Fatal("POST search was downgraded to GET")
			}
		})
	}
}

func TestInputEdgeCasesRejected(t *testing.T) {
	if _, err := ValidateISODate("0000-01-01"); err == nil {
		t.Error("year 0000 accepted")
	}
	for _, r := range []rune{0x2060, 0x00ad, 0x3164, 0xfe0f, 0xe0001} {
		if err := ValidateFilterText("text", string(r), 10); err == nil {
			t.Errorf("invisible rune U+%04X accepted as a filter", r)
		}
	}
}
