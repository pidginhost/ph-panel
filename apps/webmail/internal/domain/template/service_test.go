package template

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const validHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestValidateMirrorsTemplateConstraints(t *testing.T) {
	valid := Template{
		Name:             "Welcome",
		Subject:          strings.Repeat("s", 998),
		BodyText:         strings.Repeat("t", 1<<20),
		BodyHTML:         strings.Repeat("h", 1<<20),
		AttachmentHashes: []string{validHash},
	}
	if err := Validate(valid); err != nil {
		t.Fatalf("valid template rejected: %v", err)
	}

	cases := []struct {
		name string
		in   Template
		want error
	}{
		{
			name: "empty name",
			in:   withTemplateName(valid, " \t\n "),
			want: ErrEmptyName,
		},
		{
			name: "name too long",
			in:   withTemplateName(valid, strings.Repeat("n", 129)),
			want: ErrNameTooLong,
		},
		{
			name: "subject too long",
			in:   withTemplateSubject(valid, strings.Repeat("s", 999)),
			want: ErrSubjectTooLong,
		},
		{
			name: "text body too large",
			in:   withTemplateBodyText(valid, strings.Repeat("t", (1<<20)+1)),
			want: ErrBodyTooLarge,
		},
		{
			name: "html body too large",
			in:   withTemplateBodyHTML(valid, strings.Repeat("h", (1<<20)+1)),
			want: ErrBodyTooLarge,
		},
		{
			name: "too many attachments",
			in:   withTemplateHashes(valid, append(make([]string, 32), validHash)),
			want: ErrTooManyAttachments,
		},
		{
			name: "uppercase hash",
			in:   withTemplateHashes(valid, []string{"A123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}),
			want: ErrInvalidAttachmentHash,
		},
		{
			name: "short hash",
			in:   withTemplateHashes(valid, []string{"abc"}),
			want: ErrInvalidAttachmentHash,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := Validate(tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("Validate() got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestServiceRejectsInvalidScopeBeforeRepo(t *testing.T) {
	svc, err := NewService(NewRepo(nil))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	ctx := context.Background()
	validTemplate := Template{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		Name:           "Welcome",
	}

	if _, err := svc.Create(ctx, Template{Name: "Welcome"}); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Create nil account id: got %v, want ErrInvalidAccountID", err)
	}
	missingID := validTemplate
	missingID.ID = uuid.Nil
	if _, err := svc.Update(ctx, missingID); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Update nil template id: got %v, want ErrInvalidTemplateID", err)
	}
	if _, err := svc.List(ctx, uuid.Nil); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("List nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := svc.Get(ctx, uuid.Nil, uuid.New()); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Get nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if _, err := svc.Get(ctx, validTemplate.EmailAccountID, uuid.Nil); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Get nil template id: got %v, want ErrInvalidTemplateID", err)
	}
	if err := svc.Delete(ctx, uuid.Nil, uuid.New()); !errors.Is(err, ErrInvalidAccountID) {
		t.Fatalf("Delete nil account id: got %v, want ErrInvalidAccountID", err)
	}
	if err := svc.Delete(ctx, validTemplate.EmailAccountID, uuid.Nil); !errors.Is(err, ErrInvalidTemplateID) {
		t.Fatalf("Delete nil template id: got %v, want ErrInvalidTemplateID", err)
	}
}

func TestToWireEmitsEmptyAttachmentHashes(t *testing.T) {
	body, err := json.Marshal(Template{Name: "Empty hashes"}.ToWire())
	if err != nil {
		t.Fatalf("marshal wire: %v", err)
	}
	if !strings.Contains(string(body), `"attachment_hashes":[]`) {
		t.Fatalf("attachment_hashes must be present as an empty array, got %s", body)
	}
}

func withTemplateName(in Template, name string) Template {
	in.Name = name
	return in
}

func withTemplateSubject(in Template, subject string) Template {
	in.Subject = subject
	return in
}

func withTemplateBodyText(in Template, body string) Template {
	in.BodyText = body
	return in
}

func withTemplateBodyHTML(in Template, body string) Template {
	in.BodyHTML = body
	return in
}

func withTemplateHashes(in Template, hashes []string) Template {
	in.AttachmentHashes = hashes
	return in
}
