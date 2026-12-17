package servicev1

import (
	"net/http"
	"os"
	"regexp"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
)

func TestServiceAPIDocumentsEveryRoute(t *testing.T) {
	r := chi.NewRouter()
	new(Handler).Routes(r)
	var routes []string
	require.NoError(t, chi.Walk(r, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, method+" "+path)
		return nil
	}))
	b, err := os.ReadFile("../../../../docs/book/src/service-api.md")
	require.NoError(t, err)
	var docs []string
	for _, m := range regexp.MustCompile("(?m)^### `([A-Z]+ /[^`]+)`$").FindAllStringSubmatch(string(b), -1) {
		docs = append(docs, m[1])
	}
	require.ElementsMatch(t, routes, docs)
}
