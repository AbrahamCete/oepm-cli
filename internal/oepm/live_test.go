package oepm

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

func liveClient(t *testing.T) *Client {
	t.Helper()
	if os.Getenv("OEPM_LIVE") != "1" {
		t.Skip("set OEPM_LIVE=1 to run live OEPM API tests")
	}
	return NewClient()
}

func liveContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(context.Background(), DefaultTimeout)
}

func TestLiveLatest(t *testing.T) {
	c := liveClient(t)
	for _, tomo := range []int{1, 2, 3} {
		ctx, cancel := liveContext(t)
		res, err := c.Latest(ctx, tomo)
		cancel()
		if err != nil {
			t.Fatalf("Latest(tomo=%d): %v", tomo, err)
		}
		if res.Tomo != tomo || res.Publication.FechaPublicacion == nil || *res.Publication.FechaPublicacion == "" {
			t.Fatalf("Latest(tomo=%d) unexpected result: %+v", tomo, res)
		}
		if res.Source.Attribution != AttributionText || res.Source.License != LicenseURL {
			t.Fatalf("Latest(tomo=%d) missing attribution: %+v", tomo, res.Source)
		}
		if res.Publication.Tomo == nil || *res.Publication.Tomo != tomo {
			t.Fatalf("Latest(tomo=%d) response tomo mismatch: %+v", tomo, res.Publication.Tomo)
		}
		t.Logf("tomo %d latest: fecha=%s id=%v pdf=%v", tomo, *res.Publication.FechaPublicacion, *res.Publication.ID, ptrString(res.Publication.IDPdfUcm))
	}
}

func ptrString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestLiveByDate(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := liveContext(t)
	latest, err := c.Latest(ctx, 1)
	cancel()
	if err != nil {
		t.Fatalf("Latest for date discovery: %v", err)
	}
	iso := *latest.Publication.FechaPublicacion
	ctx, cancel = liveContext(t)
	res, err := c.ByDate(ctx, 1, iso)
	cancel()
	if err != nil {
		t.Fatalf("ByDate(%s): %v", iso, err)
	}
	if !res.Found || res.Publication == nil || res.FechaOEPM == "" {
		t.Fatalf("ByDate(%s) expected publication, got %+v", iso, res)
	}
	t.Logf("date %s -> OEPM %s found=%v idPdf=%v", res.Fecha, res.FechaOEPM, res.Found, ptrString(res.Publication.IDPdfUcm))
}

func TestLiveSearch(t *testing.T) {
	c := liveClient(t)
	cases := []SearchFilters{
		{Tomo: 1, Texto: "marca", Fin: 2},
		{Tomo: 2, Texto: "patente", Fin: 1},
		{Tomo: 3, Texto: "diseño", Fin: 1},
	}
	for _, f := range cases {
		ctx, cancel := liveContext(t)
		res, err := c.Search(ctx, f)
		cancel()
		if err != nil {
			t.Fatalf("Search(%+v): %v", f, err)
		}
		if res.Totales == nil || *res.Totales <= 0 {
			t.Fatalf("Search(%+v) expected totals > 0, got %+v", f, res.Totales)
		}
		if len(res.Registros) == 0 {
			t.Fatalf("Search(%+v) expected records", f)
		}
		if res.Source.Attribution != AttributionText {
			t.Fatalf("Search(%+v) missing attribution", f)
		}
		t.Logf("search tomo=%d text=%q denom=%q totals=%d returned=%d", f.Tomo, f.Texto, f.Denominacion, *res.Totales, res.Devueltos)
	}
}

func TestLiveCatalog(t *testing.T) {
	c := liveClient(t)
	for _, tomo := range []int{1, 2, 3} {
		ctx, cancel := liveContext(t)
		res, err := c.Catalog(ctx, tomo)
		cancel()
		if err != nil {
			t.Fatalf("Catalog(%d): %v", tomo, err)
		}
		if len(res.Capitulos) == 0 || len(res.Modalidades) == 0 {
			t.Fatalf("Catalog(%d) returned empty catalog: %+v", tomo, res)
		}
		if tomo == 3 && len(res.Leyes) == 0 {
			t.Fatalf("Catalog(3) expected leyes")
		}
		t.Logf("catalog tomo=%d leyes=%d capitulos=%d modalidades=%d", tomo, len(res.Leyes), len(res.Capitulos), len(res.Modalidades))
	}
}

func liveRetry[T any](t *testing.T, name string, fn func(context.Context) (T, error)) T {
	t.Helper()
	var zero T
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		ctx, cancel := liveContext(t)
		v, err := fn(ctx)
		cancel()
		if err == nil {
			return v
		}
		lastErr = err
	}
	t.Fatalf("%s: %v", name, lastErr)
	return zero
}

func TestLiveCVE(t *testing.T) {
	c := liveClient(t)
	t.Parallel()
	res := liveRetry(t, "CVE", func(ctx context.Context) (*CVEResult, error) {
		return c.CVE(ctx, "CVE-BOPI-T1-20120402-00020345")
	})
	if len(res.Paginas) == 0 || len(res.Publicacion) == 0 {
		t.Fatalf("CVE expected publication and pages: %+v", res)
	}
	t.Logf("cve=%s pages=%d publication=%s", res.CVE, len(res.Paginas), string(res.Publicacion))

	info := liveRetry(t, "PDFInfo(159495)", func(ctx context.Context) (string, error) {
		return c.PDFInfo(ctx, 159495)
	})
	if info == "" {
		t.Fatal("PDFInfo returned empty CVE")
	}
	t.Logf("pdf info 159495 -> %s", info)
}

// Garbage that no OEPM record contains; a filter that OEPM honours must return no rows for it.
const liveGarbage = "zzqqxxyy"

func liveSearch(t *testing.T, c *Client, f SearchFilters) *SearchResult {
	t.Helper()
	ctx, cancel := liveContext(t)
	defer cancel()
	res, err := c.Search(ctx, f)
	if err != nil {
		t.Fatalf("Search(%+v): %v", f, err)
	}
	return res
}

func liveTotal(t *testing.T, c *Client, f SearchFilters) int {
	t.Helper()
	res := liveSearch(t, c, f)
	if len(res.Registros) == 0 {
		return 0
	}
	if res.Totales == nil {
		t.Fatalf("Search(%+v) returned rows without a total", f)
	}
	return *res.Totales
}

// TestLiveFiltersReduceTotals proves that each filter selects a non-empty strict subset
// and that a garbage value selects nothing.
func TestLiveFiltersReduceTotals(t *testing.T) {
	c := liveClient(t)
	const from, to = "2026-12-21", "2026-12-23"
	tests := []struct {
		name string
		tomo int
		set  func(*SearchFilters, string)
		good string
		bad  string
	}{
		{"denominacion", 1, func(f *SearchFilters, v string) { f.Denominacion = v }, "zara", liveGarbage},
		{"niza", 1, func(f *SearchFilters, v string) { f.Niza = v }, "25", liveGarbage},
		{"viena", 1, func(f *SearchFilters, v string) { f.Viena = []string{v} }, "260101", "999999"},
		{"modalidad", 1, func(f *SearchFilters, v string) { f.Modalidad = v }, "1", "99999"},
		{"capitulo", 1, func(f *SearchFilters, v string) { f.Capitulo = v }, "13", "99999"},
		{"capitulo", 3, func(f *SearchFilters, v string) { f.Capitulo = v }, "32", "99999"},
		{"locarno", 3, func(f *SearchFilters, v string) { f.Locarno = v }, "06", liveGarbage},
		{"ley", 3, func(f *SearchFilters, v string) { f.Ley = v }, "5", "99999"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := SearchFilters{Tomo: tt.tomo, FechaDesde: from, FechaHasta: to, Fin: 1}
			good, bad := base, base
			tt.set(&good, tt.good)
			tt.set(&bad, tt.bad)
			all, some, none := liveTotal(t, c, base), liveTotal(t, c, good), liveTotal(t, c, bad)
			t.Logf("tomo %d %s: unfiltered=%d %q=%d %q=%d", tt.tomo, tt.name, all, tt.good, some, tt.bad, none)
			if some <= 0 || some >= all || none != 0 {
				t.Fatal("filter is not honoured upstream")
			}
		})
	}
}

func TestLiveDenominacion(t *testing.T) {
	c := liveClient(t)
	t.Parallel()
	total := liveTotal(t, c, SearchFilters{Tomo: 1, Denominacion: "ZARA", Fin: 1})
	if total <= 0 || total > 100000 {
		t.Fatalf("Tomo 1 ZARA total = %d, want a filtered subset", total)
	}
	t.Logf("tomo 1 denominacion ZARA: %d", total)
}

// TestLiveDenominacionIsIgnoredOutsideTomo1 pins the reason the client rejects the filter
// for Tomo 2 and 3. If it fails, OEPM has started to honour the filter there.
func TestLiveDenominacionIsIgnoredOutsideTomo1(t *testing.T) {
	c := liveClient(t)
	for _, tomo := range []int{2, 3} {
		totals := map[string]string{}
		for _, text := range []string{"", "bicicleta", liveGarbage} {
			body := BuildSearchBody(SearchFilters{Tomo: tomo, Denominacion: text, FechaDesde: "2026-12-21", FechaHasta: "2026-12-23"})
			payload, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := liveContext(t)
			raw, err := c.postReadOnlyJSON(ctx, "/buscarAnotaciones", values("inicio", "0", "fin", "1", "columna", "fecha_PUBLICACION", "orden", "0"), payload, "buscarAnotaciones")
			cancel()
			if err != nil {
				t.Fatalf("raw search: %v", err)
			}
			var rows []struct {
				Totales string `json:"totales"`
			}
			if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
				t.Fatalf("raw search rows = %s, %v", raw, err)
			}
			totals[text] = rows[0].Totales
		}
		t.Logf("tomo %d raw totals by denominacion: %v", tomo, totals)
		if totals["bicicleta"] != totals[""] || totals[liveGarbage] != totals[""] {
			t.Fatalf("tomo %d now honours denominacion: %v", tomo, totals)
		}
		wantErrorKind(t, ValidateSearchFilters(SearchFilters{Tomo: tomo, Denominacion: "bicicleta", Fin: 1}), "validation")
	}
}

func TestLiveInventor(t *testing.T) {
	c := liveClient(t)
	t.Parallel()
	all := liveTotal(t, c, SearchFilters{Tomo: 2, Texto: "patente", Fin: 1})
	some := liveTotal(t, c, SearchFilters{Tomo: 2, Inventor: "TESLA", Fin: 1})
	none := liveTotal(t, c, SearchFilters{Tomo: 2, Texto: "patente", Inventor: liveGarbage, Fin: 1})
	noCIP := liveTotal(t, c, SearchFilters{Tomo: 2, Texto: "patente", CIP: liveGarbage, Fin: 1})
	t.Logf("patente=%d inventor TESLA=%d inventor garbage=%d cip garbage=%d", all, some, none, noCIP)
	if all <= 0 || some <= 0 || none != 0 || noCIP != 0 {
		t.Fatal("inventor or cip filter is not honoured upstream")
	}
}

func TestLiveSubcapitulo(t *testing.T) {
	c := liveClient(t)
	base := SearchFilters{Tomo: 1, Texto: "marca", Capitulo: "13", Fin: 1}
	good, bad := base, base
	good.Subcapitulo, bad.Subcapitulo = "36", "99999"
	all, some, none := liveTotal(t, c, base), liveTotal(t, c, good), liveTotal(t, c, bad)
	t.Logf("chapter 13: all=%d subchapter 36=%d subchapter 99999=%d", all, some, none)
	if some <= 0 || some >= all || none != 0 {
		t.Fatal("subcapitulo is not honoured upstream")
	}
}

func TestLivePagination(t *testing.T) {
	c := liveClient(t)
	seen := map[string]bool{}
	for _, offset := range []int{0, 20, 40} {
		res := liveSearch(t, c, SearchFilters{Tomo: 1, Texto: "marca", Inicio: offset, Fin: 20})
		if len(res.Registros) != 20 {
			t.Fatalf("offset %d returned %d rows, want 20", offset, len(res.Registros))
		}
		for _, r := range res.Registros {
			if seen[*r.ID] {
				t.Fatalf("row %s appears on two pages", *r.ID)
			}
			seen[*r.ID] = true
		}
	}
	deep := liveSearch(t, c, SearchFilters{Tomo: 1, Texto: "marca", Inicio: 1000, Fin: 5})
	if len(deep.Registros) != 5 || seen[*deep.Registros[0].ID] {
		t.Fatalf("offset 1000 returned %d rows", len(deep.Registros))
	}
	t.Logf("3 pages of 20: %d distinct rows; offset 1000 reachable", len(seen))
}

func TestLiveOrder(t *testing.T) {
	c := liveClient(t)
	for tomo, text := range map[int]string{1: "marca", 2: "patente", 3: "diseño"} {
		dates := [2]time.Time{}
		for orden := range dates {
			res := liveSearch(t, c, SearchFilters{Tomo: tomo, Texto: text, Fin: 5, Orden: orden})
			var prev time.Time
			for i, r := range res.Registros {
				d, err := time.Parse("02/01/2006", ptrString(r.FechaPublicacion))
				if err != nil {
					t.Fatalf("record date: %v", err)
				}
				if i == 0 {
					dates[orden] = d
				} else if (orden == 0 && d.After(prev)) || (orden == 1 && d.Before(prev)) {
					t.Fatalf("tomo %d orden %d is not sorted: %v then %v", tomo, orden, prev, d)
				}
				prev = d
			}
		}
		t.Logf("tomo %d: orden 0 starts %s, orden 1 starts %s", tomo, dates[0].Format("2006-01-02"), dates[1].Format("2006-01-02"))
		if !dates[0].After(dates[1]) {
			t.Fatalf("tomo %d: orden 0 is not newest first", tomo)
		}
	}
}

func TestLiveNotFound(t *testing.T) {
	c := liveClient(t)
	t.Parallel()
	for _, cve := range []string{"CVE-BOPI-T1-20990101-00000001", "CVE-BOPI-T2-20261223-99999999"} {
		ctx, cancel := liveContext(t)
		_, err := c.CVE(ctx, cve)
		cancel()
		wantErrorKind(t, err, "notfound")
	}
	for _, date := range []string{"2026-12-20", "2030-01-01"} {
		ctx, cancel := liveContext(t)
		_, err := c.ByDate(ctx, 1, date)
		cancel()
		wantErrorKind(t, err, "notfound")
	}
}
