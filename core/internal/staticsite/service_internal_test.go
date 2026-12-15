package staticsite

import (
	"context"
	"errors"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

// fakeFiles is a node file tree reached through Browse. A directory in
// broken fails to list although it exists.
type fakeFiles struct {
	agentv1.FileServiceClient
	files  []string
	broken map[string]bool
	calls  []string
}

func (f *fakeFiles) Browse(_ context.Context, req *agentv1.BrowseRequest, _ ...grpc.CallOption) (*agentv1.BrowseResponse, error) {
	dir := req.GetPath()
	f.calls = append(f.calls, dir)
	if f.broken[dir] {
		return nil, status.Error(codes.Unknown, "file worker browse failed: input/output error")
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	seen := map[string]bool{}
	resp := &agentv1.BrowseResponse{}
	for _, file := range f.files {
		rest, ok := strings.CutPrefix(file, prefix)
		if !ok {
			continue
		}
		name, _, isDir := strings.Cut(rest, "/")
		if !seen[name] {
			seen[name] = true
			resp.Entries = append(resp.Entries, &agentv1.FileEntry{Name: name, IsDir: isDir, Path: path.Join(dir, name)})
		}
	}
	if dir != "" && len(resp.Entries) == 0 {
		return nil, status.Error(codes.Unknown, "file worker browse failed: no such file or directory")
	}
	return resp, nil
}

func TestStaticSiteNodeFilesExists(t *testing.T) {
	files := []string{"public_html/index.php", "public_html/wp-config.php", "public_html/blog/index.php",
		"public_html/wp-config.php.bak/readme"}
	for _, tc := range []struct {
		name   string
		file   string
		broken []string
		want   bool
		err    bool
	}{
		{"file at the top", "public_html/wp-config.php", nil, true, false},
		{"file missing from an existing folder", "public_html/blog/wp-config.php", nil, false, false},
		{"folder missing", "public_html/shop/wp-config.php", nil, false, false},
		{"folders missing up to the home", "gone/deep/wp-config.php", nil, false, false},
		{"directory of that name is not the file", "public_html/wp-config.php.bak", nil, false, false},
		{"folder that exists but cannot be listed", "public_html/blog/wp-config.php", []string{"public_html/blog"}, false, true},
		{"folder missing from a listed parent", "public_html/shop/wp-config.php", []string{"public_html/shop", ""}, false, false},
		{"home that cannot be listed", "gone/deep/wp-config.php", []string{""}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeFiles{files: files, broken: map[string]bool{}}
			for _, dir := range tc.broken {
				fake.broken[dir] = true
			}
			got, err := nodeFiles{client: fake, tenant: "t", timeout: time.Second}.exists(t.Context(), tc.file)
			if tc.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

type blockingSites struct {
	agentv1.SiteServiceClient
}

func (blockingSites) GetSite(ctx context.Context, _ *agentv1.GetSiteRequest, _ ...grpc.CallOption) (*agentv1.GetSiteResponse, error) {
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

// A node that never answers costs the status call nodeTimeout, not the
// caller's whole deadline.
func TestStaticSiteStatusGivesUpAfterTheNodeTimeout(t *testing.T) {
	s := &Service{
		nodeTimeout: 50 * time.Millisecond,
		dialSites: func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			return blockingSites{}, func() error { return nil }, nil
		},
	}
	started := time.Now()
	_, err := s.readSite(t.Context(), uuid.New(), uuid.NewString(), "x.test")
	require.Error(t, err)
	assert.Less(t, time.Since(started), 2*time.Second)

	s.dialSites = nil
	_, err = s.readSite(t.Context(), uuid.New(), uuid.NewString(), "x.test")
	require.Error(t, err, "no dialer reads as a node that does not answer")

	s.dialSites = func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		return nil, nil, errors.New("dial refused")
	}
	_, err = s.readSite(t.Context(), uuid.New(), uuid.NewString(), "x.test")
	require.Error(t, err)
}

func TestStaticSiteValidSPAMode(t *testing.T) {
	for mode, want := range map[string]bool{"auto": true, "on": true, "off": true, "": false, "On": false, "yes": false} {
		assert.Equal(t, want, validSPAMode(mode), mode)
	}
}
