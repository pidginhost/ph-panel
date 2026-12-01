package mailclient

// Register go-message's charset table so display text in legacy charsets
// decodes to UTF-8. mimeReader bypasses charset conversion for attachments
// to preserve the original file bytes in downloads and reported sizes.
import _ "github.com/emersion/go-message/charset"
