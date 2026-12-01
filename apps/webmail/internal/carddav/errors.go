package carddav

import (
	"errors"
	"fmt"
	"net/http"

	dav "github.com/emersion/go-webdav"
)

var errAuthMissing = errors.New("carddav: request not authenticated")

func davNotFound(label string) error {
	return dav.NewHTTPError(http.StatusNotFound, fmt.Errorf("carddav: %s not found", label))
}

func davBadRequest(reason string) error {
	return dav.NewHTTPError(http.StatusBadRequest, errors.New("carddav: "+reason))
}
