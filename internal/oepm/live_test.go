package oepm

import (
	"context"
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
	return context.WithTimeout(context.Background(), 40*time.Second)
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
		t.Logf("tomo %d latest: fecha=%s id=%v pdf=%v", tomo, *res.Publication.FechaPublicacion, res.Publication.ID, ptrString(res.Publication.IDPdfUcm))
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
		{Tomo: 2, Denominacion: "bicicleta", Fin: 1},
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
