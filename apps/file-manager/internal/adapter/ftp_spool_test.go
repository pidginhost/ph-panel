package adapter

import (
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpooledFileRemovesTemporaryData(t *testing.T) {
	for _, closeEarly := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal close", true: "close error"}[closeEarly], func(t *testing.T) {
			tmp, err := os.CreateTemp(t.TempDir(), "ftp-*")
			require.NoError(t, err)
			f := spooledFile{tmp}
			_, err = io.WriteString(f, "downloaded contents")
			require.NoError(t, err)
			_, err = f.Seek(0, io.SeekStart)
			require.NoError(t, err)
			data, err := io.ReadAll(f)
			require.NoError(t, err)
			assert.Equal(t, "downloaded contents", string(data))
			info, err := f.Stat()
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			if closeEarly {
				require.NoError(t, tmp.Close())
				assert.ErrorIs(t, f.Close(), os.ErrClosed)
			} else {
				require.NoError(t, f.Close())
			}
			_, err = os.Stat(tmp.Name())
			assert.ErrorIs(t, err, os.ErrNotExist)
			_, err = tmp.Read(make([]byte, 1))
			assert.ErrorIs(t, err, os.ErrClosed)
		})
	}
}
