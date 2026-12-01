package httputil

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// FieldErrors collects validation errors by field name.
type FieldErrors map[string]string

func (fe FieldErrors) HasErrors() bool {
	return len(fe) > 0
}

func (fe FieldErrors) Respond(w http.ResponseWriter) {
	msgs := make([]string, 0, len(fe))
	for field, msg := range fe {
		msgs = append(msgs, fmt.Sprintf("%s: %s", field, msg))
	}
	RespondError(w, http.StatusUnprocessableEntity, strings.Join(msgs, "; "))
}

func ValidateRequired(errors FieldErrors, field, value string) {
	if strings.TrimSpace(value) == "" {
		errors[field] = "required"
	}
}

func ValidateMinLength(errors FieldErrors, field, value string, min int) {
	if len(value) < min {
		errors[field] = fmt.Sprintf("must be at least %d characters", min)
	}
}

var emailRegex = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)

func ValidateEmail(errors FieldErrors, field, value string) {
	if value != "" && !emailRegex.MatchString(value) {
		errors[field] = "invalid email format"
	}
}
