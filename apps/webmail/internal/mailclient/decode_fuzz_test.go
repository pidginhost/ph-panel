package mailclient

import (
	"strings"
	"testing"
)

// FuzzDecodeHeader drives the RFC 2047 encoded-word header decoder with
// adversarial input. decodeHeader runs on untrusted header fields from
// fetched mail (Subject, From display names, attachment filenames), so
// the security-critical properties are that it never panics and never
// amplifies its input into an unbounded allocation. The fuzzer asserts:
//
//   - the decoder never panics on arbitrary input;
//   - the decoded output stays within a sane multiple of the input size
//     (charset widening can at most roughly double the encoded bytes), so
//     a crafted encoded-word cannot be used as an allocation bomb.
func FuzzDecodeHeader(f *testing.F) {
	f.Add("Subject: plain text")
	f.Add("=?utf-8?B?aGVsbG8=?=")
	f.Add("=?iso-8859-1?Q?=A1Hola=21?=")
	f.Add("=?utf-8?Q?=E2=98=BA?= mixed =?utf-8?B?d29ybGQ=?=")
	f.Add("=?utf-8?B?" + strings.Repeat("QQ", 4096) + "?=")
	f.Add("=?bogus-charset?B?aGk=?=")
	f.Add("=?utf-8?X?broken?=")
	f.Add("")

	f.Fuzz(func(t *testing.T, s string) {
		out := decodeHeader(s)
		if len(out) > 16*len(s)+256 {
			t.Fatalf("decoded header grew unreasonably: in=%d out=%d", len(s), len(out))
		}
	})
}
