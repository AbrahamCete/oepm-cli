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
	MaxFin         = 200
	DefaultFin     = 20
	MaxTextLength  = 256
	MaxFieldLength = 128
	MaxVienaItems  = 10
)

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
	if err != nil || t.Format("2006-01-02") != s {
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
	if !hasFilter {
		return &ValidationError{Message: "search requires at least one filter (for example --text, --denominacion, --titular, or --inventor)"}
	}
	if f.Inicio < MinInicio {
		return &ValidationError{Message: fmt.Sprintf("inicio must be between %d and %d", MinInicio, MaxFin)}
	}
	if f.Fin < f.Inicio || f.Fin > MaxFin {
		return &ValidationError{Message: fmt.Sprintf("fin must be between inicio and %d", MaxFin)}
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
	return BusquedaAnotacionBody{
		Tomo:                  fmt.Sprintf("%d", f.Tomo),
		TextoBusqueda:         f.Texto,
		DenominacionTexto:     f.Denominacion,
		SolicitanteTitular:    f.Titular,
		Inventor:              f.Inventor,
		NumeroSolicitud:       f.NumeroSolicitud,
		SelectedModalidadID:   f.Modalidad,
		SelectedCapituloID:    f.Capitulo,
		SelectedSubcapituloID: f.Subcapitulo,
		ClasificacionNiza:     f.Niza,
		ClasificacionCIP:      f.CIP,
		ClasificacionViena:    viena,
	}
}
