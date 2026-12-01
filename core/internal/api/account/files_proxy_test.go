package account

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

type directoryUsageClientStub struct {
	agentv1.FileServiceClient
	request  *agentv1.DirectoryUsageRequest
	response *agentv1.DirectoryUsageResponse
	err      error
}

func (s *directoryUsageClientStub) DirectoryUsage(
	_ context.Context,
	req *agentv1.DirectoryUsageRequest,
	_ ...grpc.CallOption,
) (*agentv1.DirectoryUsageResponse, error) {
	s.request = req
	return s.response, s.err
}

func TestFetchDirectoryUsageMapsAgentResponse(t *testing.T) {
	client := &directoryUsageClientStub{
		response: &agentv1.DirectoryUsageResponse{Entries: []*agentv1.DirUsageEntry{
			{Name: "assets", Path: "public_html/assets", IsDir: true, Size: 500},
			{Name: "index.php", Path: "public_html/index.php", Size: 100},
		}},
	}

	entries, err := fetchDirectoryUsage(t.Context(), client, "tenant-id", "public_html")

	require.NoError(t, err)
	require.Equal(t, &agentv1.DirectoryUsageRequest{
		TenantId: "tenant-id",
		Path:     "public_html",
	}, client.request)
	require.Equal(t, []map[string]interface{}{
		{"name": "assets", "path": "public_html/assets", "is_dir": true, "size": int64(500)},
		{"name": "index.php", "path": "public_html/index.php", "is_dir": false, "size": int64(100)},
	}, entries)
}

func TestFetchDirectoryUsageReturnsAgentError(t *testing.T) {
	client := &directoryUsageClientStub{err: errors.New("scan failed")}

	entries, err := fetchDirectoryUsage(t.Context(), client, "tenant-id", ".")

	require.Nil(t, entries)
	require.EqualError(t, err, "scan failed")
}
