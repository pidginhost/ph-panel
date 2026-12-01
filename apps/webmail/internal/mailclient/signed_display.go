package mailclient

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"

	"github.com/emersion/go-message/textproto"
)

// CheckSignedDisplay checks that the message view can only display content
// from signedEntity. The caller must verify its detached S/MIME signature.
// A parse error would make FetchMessage display the unsigned raw envelope.
func CheckSignedDisplay(raw, signedEntity []byte) error {
	r, err := newMIMEReader(raw)
	if err != nil {
		return fmt.Errorf("signed display envelope: %w", err)
	}
	// Use the view's header parser and parameter decoding. A boundary supplied
	// by the verifier can split a completely different part of the same body.
	contentType, params, err := r.Header.ContentType()
	if err != nil || contentType != "multipart/signed" {
		return errors.New("signed display: view does not see multipart/signed")
	}
	mr := textproto.NewMultipartReader(r.root.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		return fmt.Errorf("signed display first part: %w", err)
	}
	body, err := io.ReadAll(part)
	if err != nil {
		return fmt.Errorf("signed display first body: %w", err)
	}
	if !sameSignedPart(part.Header, body, signedEntity) {
		return errors.New("signed display: first part differs from signed entity")
	}
	part, err = mr.NextPart()
	if err != nil {
		return fmt.Errorf("signed display signature part: %w", err)
	}
	// The second part is unsigned. Only signature metadata is hidden by the
	// view; a text part, attachment, or multipart here could supply content.
	contentType, _, err = mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || (contentType != "application/pkcs7-signature" && contentType != "application/x-pkcs7-signature") {
		return errors.New("signed display: second part is not signature metadata")
	}
	if _, err := io.Copy(io.Discard, part); err != nil {
		return fmt.Errorf("signed display signature body: %w", err)
	}
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		if err != nil {
			return fmt.Errorf("signed display closing boundary: %w", err)
		}
		return errors.New("signed display: unexpected extra part")
	}
	if _, err := parseDisplayParts(raw); err != nil {
		return fmt.Errorf("signed display fallback: %w", err)
	}
	return nil
}

// Both sides use the view's header parser so header order and raw field
// bytes, as well as the undecoded body, must agree with the signed entity.
func sameSignedPart(header textproto.Header, body, raw []byte) bool {
	br := bufio.NewReader(bytes.NewReader(raw))
	wantHeader, err := textproto.ReadHeader(br)
	if err != nil {
		return false
	}
	wantBody, err := io.ReadAll(br)
	if err != nil || !bytes.Equal(body, wantBody) {
		return false
	}
	got, want := header.Fields(), wantHeader.Fields()
	for got.Next() {
		if !want.Next() {
			return false
		}
		gotRaw, gotErr := got.Raw()
		wantRaw, wantErr := want.Raw()
		if gotErr != nil || wantErr != nil || !bytes.Equal(gotRaw, wantRaw) {
			return false
		}
	}
	return !want.Next()
}
