package methods

import "errors"

// Sentinel errors the Sender returns to refuse a send whose
// compose-time crypto intent cannot be honoured safely. The Email/send
// handler maps each to an invalidArguments problem with a stable detail
// code so the SPA can surface a precise message. Returning these
// instead of silently sending protects the user from believing a
// message was signed or encrypted when it was not.
var (
	// ErrSmimeSigningUnavailable is returned when SignSmime is set but
	// the runtime has no S/MIME signer wired. Sending unsigned would
	// misrepresent the message as signed, so the send fails instead.
	ErrSmimeSigningUnavailable = errors.New("methods: s/mime signing requested but not configured")

	// ErrOpenpgpBodyNotArmored is returned when an OpenPGP sign or
	// encrypt bit is set but the body the SPA posted carries no PGP
	// armor. The browser does the OpenPGP crypto before posting, so a
	// missing armor block means it did not run and the body is still
	// cleartext.
	ErrOpenpgpBodyNotArmored = errors.New("methods: openpgp requested but message body is not pgp-armored")

	// ErrOpenpgpEncryptWithAttachments is returned when EncryptOpenpgp is
	// set together with SignOpenpgp and attachments. That combination uses
	// the inline-OpenPGP path (the browser armors a signed-and-encrypted
	// body), which covers only the body, so attachments would ride in
	// cleartext. Encrypt-without-sign uses the server-side PGP/MIME path,
	// which covers attachments and is not rejected here.
	ErrOpenpgpEncryptWithAttachments = errors.New("methods: signed-and-encrypted openpgp send cannot include attachments")

	// ErrOpenpgpEncryptUnavailable is returned when EncryptOpenpgp is set
	// for the server-side PGP/MIME path but no encryptor is wired. Sending
	// in the clear would misrepresent the message as encrypted.
	ErrOpenpgpEncryptUnavailable = errors.New("methods: openpgp encryption requested but not configured")

	// ErrOpenpgpNoRecipientKey is returned when a recipient has no trusted
	// public key in the sender's ring, so the message cannot be encrypted
	// to them. Sending fails closed rather than dropping the recipient or
	// sending in the clear.
	ErrOpenpgpNoRecipientKey = errors.New("methods: no trusted openpgp key for a recipient")
)
