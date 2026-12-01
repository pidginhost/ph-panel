package caldav

import (
	"errors"
	"fmt"
	"net/http"

	dav "github.com/emersion/go-webdav"
)

var errAuthMissing = errors.New("caldav: request not authenticated")

func davNotFound(label string) error {
	return dav.NewHTTPError(http.StatusNotFound, fmt.Errorf("caldav: %s not found", label))
}

func davBadRequest(reason string) error {
	return dav.NewHTTPError(http.StatusBadRequest, errors.New("caldav: "+reason))
}
