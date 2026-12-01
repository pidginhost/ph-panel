package appsdk

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// DecodeJSON checks the complete body before a handler can mutate state.
// Decoding only the first value leaves trailing bytes outside the body cap.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, invalidMessage string) bool {
	if err := decodeJSON(r.Body, dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "request_too_large")
		} else {
			WriteError(w, http.StatusBadRequest, invalidMessage)
		}
		return false
	}
	return true
}

func decodeJSON(body io.Reader, dst any) error {
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	// Stream trailing whitespace so it cannot allocate another decoder buffer.
	rest := io.MultiReader(decoder.Buffered(), body)
	var buf [4096]byte
	for {
		n, err := rest.Read(buf[:])
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, c := range buf[:n] {
			if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
				return errors.New("unexpected data after JSON")
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

// WriteJSON writes a JSON response with the given status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

// WriteError writes a JSON error response.
func WriteError(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]string{"error": msg})
}
