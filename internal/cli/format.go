package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/AbrahamCete/oepm-cli/internal/oepm"
	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

func sanitizeText(s string) string { return safe.SanitizeText(s) }

func writeJSON(ctx context.Context, w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeBytesContext(ctx, w, safe.WireEscapeJSON(buf.Bytes()))
}

func ptrText(p *string) string {
	if p == nil {
		return "-"
	}
	s := sanitizeText(strings.TrimSpace(*p))
	if s == "" {
		return "-"
	}
	return s
}

func ptrIntText(p *int) string {
	if p == nil {
		return "N/D"
	}
	return strconv.Itoa(*p)
}

func ptrInt64Text(p *int64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatInt(*p, 10)
}

func truncateText(s string, max int) string {
	if len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "..."
}

func writeSourceFooter(buf *bytes.Buffer, src oepm.SourceAttribution) {
	fmt.Fprintf(buf, "Source: %s (%s)\n", sanitizeText(src.Attribution), sanitizeText(src.License))
	if src.Transport == oepm.TransportLocalLoopbackOverride {
		fmt.Fprintln(buf, "Notice: OEPM_BASE_URL loopback override active; data was fetched from a local loopback server, not the official OEPM endpoint.")
	}
}

func renderLatestHuman(ctx context.Context, w io.Writer, res *oepm.LatestResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Tomo %d latest publication\n", res.Tomo)
	fmt.Fprintf(&buf, "  Fecha: %s\n", ptrText(res.Publication.FechaPublicacion))
	fmt.Fprintf(&buf, "  ID: %s\n", ptrInt64Text(res.Publication.ID))
	fmt.Fprintf(&buf, "  PDF: %s\n", ptrText(res.Publication.IDPdfUcm))
	fmt.Fprintf(&buf, "  XML: %s\n", ptrText(res.Publication.IDXmlUcm))
	fmt.Fprintf(&buf, "  HTML: %s\n", ptrText(res.Publication.IDHtmlUcm))
	fmt.Fprintf(&buf, "  TXT: %s\n", ptrText(res.Publication.IDTxtUcm))
	writeSourceFooter(&buf, res.Source)
	return writeBytesContext(ctx, w, buf.Bytes())
}

func renderDateHuman(ctx context.Context, w io.Writer, res *oepm.DateResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Tomo %d publication for %s (%s)\n", res.Tomo, sanitizeText(res.Fecha), sanitizeText(res.FechaOEPM))
	if !res.Found || res.Publication == nil {
		fmt.Fprintln(&buf, "  No publication found for this date.")
	} else {
		p := res.Publication
		fmt.Fprintf(&buf, "  Fecha: %s\n", ptrText(p.FechaPublicacion))
		fmt.Fprintf(&buf, "  ID: %s\n", ptrInt64Text(p.ID))
		fmt.Fprintf(&buf, "  PDF: %s\n", ptrText(p.IDPdfUcm))
		fmt.Fprintf(&buf, "  XML: %s\n", ptrText(p.IDXmlUcm))
		fmt.Fprintf(&buf, "  HTML: %s\n", ptrText(p.IDHtmlUcm))
		fmt.Fprintf(&buf, "  TXT: %s\n", ptrText(p.IDTxtUcm))
	}
	writeSourceFooter(&buf, res.Source)
	return writeBytesContext(ctx, w, buf.Bytes())
}

func renderSearchHuman(ctx context.Context, w io.Writer, res *oepm.SearchResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Tomo %d BOPI search (orden %d, inicio %d, fin %d)\n", res.Tomo, res.Orden, res.Inicio, res.Fin)
	fmt.Fprintf(&buf, "  Totales: %s  Devueltos: %d\n", ptrIntText(res.Totales), res.Devueltos)
	for i, r := range res.Registros {
		fmt.Fprintf(&buf, "  [%d] %s | id=%s | fecha=%s | expediente=%s | modalidad=%s\n",
			i+1, ptrText(r.TipoAnotaciones), ptrText(r.ID), ptrText(r.FechaPublicacion),
			ptrText(r.NumExpediente), ptrText(r.Modalidad))
		if r.DenominacionesSolicitudes != nil {
			fmt.Fprintf(&buf, "      denominacion: %s\n", ptrText(r.DenominacionesSolicitudes))
		}
		if r.NombreSolicitante != nil {
			fmt.Fprintf(&buf, "      solicitante: %s\n", ptrText(r.NombreSolicitante))
		}
		if r.NombreTitular != nil {
			fmt.Fprintf(&buf, "      titular: %s\n", ptrText(r.NombreTitular))
		}
		if r.XmlAnotacion != nil {
			fmt.Fprintf(&buf, "      xml: %s\n", truncateText(ptrText(r.XmlAnotacion), 160))
		}
	}
	writeSourceFooter(&buf, res.Source)
	return writeBytesContext(ctx, w, buf.Bytes())
}

func renderCatalogHuman(ctx context.Context, w io.Writer, res *oepm.CatalogResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Tomo %d catalog\n", res.Tomo)
	if len(res.Leyes) > 0 {
		fmt.Fprintln(&buf, "Leyes:")
		for _, l := range res.Leyes {
			fmt.Fprintf(&buf, "  %s  %s\n", sanitizeText(l.ID), sanitizeText(l.Label))
		}
	}
	fmt.Fprintln(&buf, "Capitulos:")
	for _, c := range res.Capitulos {
		if c.LeyID != "" {
			fmt.Fprintf(&buf, "  [ley %s] %s  %s\n", sanitizeText(c.LeyID), sanitizeText(c.ID), sanitizeText(c.Label))
		} else {
			fmt.Fprintf(&buf, "  %s  %s\n", sanitizeText(c.ID), sanitizeText(c.Label))
		}
	}
	fmt.Fprintln(&buf, "Modalidades:")
	for _, m := range res.Modalidades {
		fmt.Fprintf(&buf, "  %s  %s\n", sanitizeText(m.ID), sanitizeText(m.Label))
	}
	writeSourceFooter(&buf, res.Source)
	return writeBytesContext(ctx, w, buf.Bytes())
}

func renderCVEHuman(ctx context.Context, w io.Writer, res *oepm.CVEResult) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "CVE: %s\n", sanitizeText(res.CVE))
	fmt.Fprintf(&buf, "  Publication: %s\n", truncateText(sanitizeText(string(res.Publicacion)), 240))
	fmt.Fprintf(&buf, "  Pages: %d\n", len(res.Paginas))
	for i, p := range res.Paginas {
		fmt.Fprintf(&buf, "  [%d] pagina=%s documento=%s id=%s\n", i+1,
			ptrText(p.IDPagina), ptrText(p.IDDocumentoUCM), ptrText(p.ID))
	}
	writeSourceFooter(&buf, res.Source)
	return writeBytesContext(ctx, w, buf.Bytes())
}
