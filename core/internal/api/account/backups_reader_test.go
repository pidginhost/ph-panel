package account

import (
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

// fakeArchiveClientStream feeds archiveStreamReader canned chunks and an
// optional terminal error so the reader's buffering and error handling
// can be tested without a live gRPC stream.
type fakeArchiveClientStream struct {
	grpc.ClientStream
	chunks [][]byte
	err    error // returned once chunks are drained; nil means io.EOF
	i      int
}

func (f *fakeArchiveClientStream) Recv() (*agentv1.BackupArchiveChunk, error) {
	if f.i < len(f.chunks) {
		c := f.chunks[f.i]
		f.i++
		return &agentv1.BackupArchiveChunk{Data: c}, nil
	}
	if f.err != nil {
		return nil, f.err
	}
	return nil, io.EOF
}

func TestArchiveStreamReader_ReassemblesChunks(t *testing.T) {
	s := &fakeArchiveClientStream{chunks: [][]byte{[]byte("hello-"), {}, []byte("tar-"), []byte("world")}}
	r := &archiveStreamReader{stream: s}
	require.NoError(t, r.prime())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "hello-tar-world", string(out))
}

func TestArchiveStreamReader_PrimeSurfacesImmediateError(t *testing.T) {
	wantErr := errors.New("snapshot not found")
	r := &archiveStreamReader{stream: &fakeArchiveClientStream{err: wantErr}}
	assert.ErrorIs(t, r.prime(), wantErr)
}

func TestArchiveStreamReader_PrimeRejectsEmptyStream(t *testing.T) {
	r := &archiveStreamReader{stream: &fakeArchiveClientStream{}} // immediate EOF
	assert.ErrorIs(t, r.prime(), io.ErrUnexpectedEOF)
}

func TestArchiveStreamReader_MidStreamErrorSurfaces(t *testing.T) {
	wantErr := errors.New("stream broke")
	r := &archiveStreamReader{stream: &fakeArchiveClientStream{
		chunks: [][]byte{[]byte("partial")},
		err:    wantErr,
	}}
	require.NoError(t, r.prime())
	out, err := io.ReadAll(r)
	assert.Equal(t, "partial", string(out))
	assert.ErrorIs(t, err, wantErr)
}

func TestArchiveStreamReader_ZeroLengthReadDoesNotReceive(t *testing.T) {
	s := &fakeArchiveClientStream{chunks: [][]byte{[]byte("payload")}}
	r := &archiveStreamReader{stream: s}

	n, err := r.Read(nil)

	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Zero(t, s.i, "a zero-length read must not consume a stream frame")
}
