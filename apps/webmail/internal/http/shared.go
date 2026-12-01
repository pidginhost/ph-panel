package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	defaultUploadMIME = "application/octet-stream"
	sniffBytes        = 512
)

func sniffPrefix(src io.Reader) ([]byte, io.Reader, error) {
	buf := make([]byte, sniffBytes)
	n, err := io.ReadFull(src, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, nil, err
	}
	prefix := append([]byte(nil), buf[:n]...)
	return prefix, io.MultiReader(bytes.NewReader(prefix), src), nil
}

func sniffedMIME(prefix []byte) string {
	if len(prefix) == 0 {
		return ""
	}
	return canonicalMIME(http.DetectContentType(prefix))
}

// canonicalMIME strips parameters and lower-cases the type/subtype so
// equality checks behave the same regardless of charset suffix or case.
func canonicalMIME(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.ToLower(strings.TrimSpace(ct))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
