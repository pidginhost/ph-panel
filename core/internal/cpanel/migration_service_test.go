package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/crypto"
	"github.com/pidginhost/phpanel/core/internal/models"
)

// fakeSource stands in for a live cPanel account.
type fakeSource struct {
	probe      *SourceProbe
	probeErr   error
	added      []string
	deleted    []string
	addErr     error
	backupReq  *BackupRequest
	backupErr  error
	archive    BackupArchive
	archiveErr error
	probe0     bool
	deleteErr  error
	onDelete   func(context.Context)
	onAdd      func(context.Context)
}

func (f *fakeSource) Probe(context.Context) (*SourceProbe, error) {
	f.probe0 = true
	return f.probe, f.probeErr
}

func (f *fakeSource) AddFTP(ctx context.Context, user, _ string) error {
	if f.onAdd != nil {
		f.onAdd(ctx)
	}
	f.added = append(f.added, user)
	return f.addErr
}

func (f *fakeSource) DeleteFTP(ctx context.Context, user string) error {
	if f.onDelete != nil {
		f.onDelete(ctx)
	}
	f.deleted = append(f.deleted, user)
	return f.deleteErr
}

func (f *fakeSource) StartFullBackupToHomedir(context.Context) (*BackupRequest, error) {
	return f.backupReq, f.backupErr
}

func (f *fakeSource) FindBackupArchive(context.Context, *BackupRequest) (BackupArchive, error) {
	return f.archive, f.archiveErr
}

// fakeAgent stands in for the destination node's MigrationService.
type fakeAgent struct {
	agentv1.MigrationServiceClient
	freeBytes uint64
	staged    *agentv1.StageArchiveRequest
	stageResp *agentv1.StageArchiveResponse
	stageErr  error
	onStage   func(context.Context)
}

func (f *fakeAgent) GetStagingStatus(context.Context, *agentv1.GetStagingStatusRequest, ...grpc.CallOption) (*agentv1.GetStagingStatusResponse, error) {
	return &agentv1.GetStagingStatusResponse{FreeBytes: f.freeBytes}, nil
}

func (f *fakeAgent) StageArchive(ctx context.Context, req *agentv1.StageArchiveRequest, _ ...grpc.CallOption) (*agentv1.StageArchiveResponse, error) {
	f.staged = req
	if f.onStage != nil {
		f.onStage(ctx)
	}
	if f.stageErr != nil {
		return nil, f.stageErr
	}
	return f.stageResp, nil
}

func okProbe() *SourceProbe {
	return &SourceProbe{
		MainDomain:    "example.com",
		BackupFeature: FeatureOn,
		QuotaMBUsed:   100,
		QuotaMBLimit:  1000,
	}
}

func TestSourceReadinessRejectsADisabledBackupFeature(t *testing.T) {
	probe := okProbe()
	probe.BackupFeature = FeatureOff

	err := checkSourceReadiness(probe)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Backup")
}

// TestSourceReadinessAcceptsAnUnknownBackupFeature: a cPanel too old to answer
// has_feature must not fail the job. cPanel's own backup error is a better
// diagnosis than a guess made here.
func TestSourceReadinessAcceptsAnUnknownBackupFeature(t *testing.T) {
	probe := okProbe()
	probe.BackupFeature = FeatureUnknown
	require.NoError(t, checkSourceReadiness(probe))
}

// TestSourceReadinessRejectsAQuotaWithNoHeadroom: cPanel builds the tarball
// inside the home directory, so an account whose remaining quota is smaller
// than what it already uses cannot hold its own backup.
func TestSourceReadinessRejectsAQuotaWithNoHeadroom(t *testing.T) {
	probe := okProbe()
	probe.QuotaMBUsed = 600
	probe.QuotaMBLimit = 1000

	err := checkSourceReadiness(probe)
	require.Error(t, err)
	require.Contains(t, err.Error(), "quota")
}

// TestSourceReadinessAcceptsAnUnlimitedAccount: an unlimited account reports a
// zero limit, and reading that as "no space" would refuse every one of them.
func TestSourceReadinessAcceptsAnUnlimitedAccount(t *testing.T) {
	probe := okProbe()
	probe.QuotaMBUsed = 90000
	probe.QuotaMBLimit = 0
	for _, unlimited := range []bool{false, true} {
		probe.QuotaUnlimited = unlimited
		require.NoError(t, checkSourceReadiness(probe))
	}
}

func TestDestinationRoomIsSizedOnGrantableSpace(t *testing.T) {
	err := checkDestinationRoom(1000, 5000)
	require.Error(t, err)
	require.Contains(t, err.Error(), "space")

	require.NoError(t, checkDestinationRoom(50000, 5000))
	require.NoError(t, checkDestinationRoom(5000, 5000))
	require.NoError(t, checkDestinationRoom(0, 0))
}

// TestStagingMintsAndAlwaysRevokesTheCredential is the security contract of
// the staging phase. The credential is rooted at the source account's own home
// by homedir=/, so a job that ends without revoking leaves a live FTP login on
// a stranger's account. Revocation runs whether the fetch succeeded or failed.
func TestStagingMintsAndAlwaysRevokesTheCredential(t *testing.T) {
	src := &fakeSource{probe: okProbe()}
	agent := &fakeAgent{stageResp: &agentv1.StageArchiveResponse{StagingId: "slot-1", ArchiveBytes: 4096}}
	job := stagingJob()

	staged, err := runStaging(t.Context(), job, src, agent, "s3cret")
	require.NoError(t, err)
	require.Equal(t, "slot-1", staged.GetStagingId())

	require.Len(t, src.added, 1, "the credential is minted for exactly one fetch")
	require.Equal(t, src.added, src.deleted, "every minted credential must be revoked")
	require.Equal(t, "backup-9.5.2026_11-02-33_bob.tar.gz", agent.staged.GetRemoteName(),
		"the node must fetch this attempt's archive by its exact name")
	require.Equal(t, "s3cret", agent.staged.GetFtpPassword())
	require.Equal(t, TenantIDForJob(job.ID).String(), agent.staged.GetTenantId(),
		"the slot is labelled with the tenant the importer will create, not the account that does not exist yet")
}

func TestStagingRevokesAfterAFailedFetch(t *testing.T) {
	src := &fakeSource{probe: okProbe()}
	agent := &fakeAgent{stageErr: errors.New("node refused")}

	_, err := runStaging(t.Context(), stagingJob(), src, agent, "s3cret")
	require.Error(t, err)
	require.Len(t, src.added, 1)
	require.Equal(t, src.added, src.deleted,
		"a failed fetch must still revoke: an unrevoked login on a stranger's account is the worst outcome")
}

// TestStagingRevokesAStaleCredentialBeforeMinting keeps the phase re-entrant.
// A job reclaimed after a panel restart re-runs staging, and cPanel refuses a
// second add_ftp for a name that already exists, so the stale one is revoked
// first -- with destroy=0, like every other revoke.
func TestStagingRevokesAStaleCredentialBeforeMinting(t *testing.T) {
	src := &fakeSource{probe: okProbe()}
	agent := &fakeAgent{stageResp: &agentv1.StageArchiveResponse{StagingId: "slot-1"}}
	job := stagingJob()
	job.SourceState.FTPUser = ftpUserForJob(job.ID)

	_, err := runStaging(t.Context(), job, src, agent, "s3cret")
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(src.deleted), 2, "the stale credential is revoked before a new one is minted")
	require.Equal(t, src.deleted[0], src.added[0], "the revoke targets the same name the mint will reuse")
}

// TestFTPUserForJobIsStableAndBounded: the name has to be reproducible so a
// reclaim revokes the credential the previous attempt minted, and short
// enough for cPanel, which builds <user>@<domain> logins from it.
func TestFTPUserForJobIsStableAndBounded(t *testing.T) {
	id := uuid.New()
	require.Equal(t, ftpUserForJob(id), ftpUserForJob(id))
	require.NotEqual(t, ftpUserForJob(id), ftpUserForJob(uuid.New()))
	require.LessOrEqual(t, len(ftpUserForJob(id)), 16)
}

func TestGenerateFTPPasswordIsUnguessable(t *testing.T) {
	seen := map[string]struct{}{}
	for i := 0; i < 64; i++ {
		pw, err := generateFTPPassword()
		require.NoError(t, err)
		require.GreaterOrEqual(t, len(pw), 24)
		_, dup := seen[pw]
		require.False(t, dup, "generated passwords must not repeat")
		seen[pw] = struct{}{}
	}
}

func stagingJob() *models.CpanelMigration {
	nodeID := uuid.New()
	accountID := uuid.New()
	return &models.CpanelMigration{
		ID:         uuid.New(),
		SourceKind: models.CpanelMigrationSourceRemote,
		SourceHost: "cpanel.example.test",
		SourcePort: 2083,
		NodeID:     &nodeID,
		AccountID:  &accountID,
		SourceState: models.CpanelSourceState{
			ArchiveName: "backup-9.5.2026_11-02-33_bob.tar.gz",
		},
	}
}

// recordingStore captures the row Create hands to the repository, so a test
// can assert on what would be persisted without a database.
type recordingStore struct {
	inserted *models.CpanelMigration
	err      error
}

func (r *recordingStore) Insert(_ context.Context, m *models.CpanelMigration) error {
	r.inserted = m
	return r.err
}

// The rest of MigrationStore is inert here: these tests observe Create, and
// fakeStore overrides the ones a phase test actually inspects.
func (r *recordingStore) UpdatePhase(context.Context, uuid.UUID, string) error { return nil }
func (r *recordingStore) MarkFailed(context.Context, uuid.UUID, string) error  { return nil }
func (r *recordingStore) MarkSucceeded(context.Context, uuid.UUID) error       { return nil }
func (r *recordingStore) AttachPlan(context.Context, uuid.UUID, json.RawMessage) error {
	return nil
}
func (r *recordingStore) AttachResult(context.Context, uuid.UUID, json.RawMessage) error {
	return nil
}
func (r *recordingStore) AttachSourceState(context.Context, uuid.UUID, models.CpanelSourceState) error {
	return nil
}
func (r *recordingStore) ClearSourceCredentials(context.Context, uuid.UUID) error    { return nil }
func (r *recordingStore) AttachArchiveName(context.Context, uuid.UUID, string) error { return nil }
func (r *recordingStore) AttachStaging(context.Context, uuid.UUID, string, int64) error {
	return nil
}
func (r *recordingStore) RewindStaging(context.Context, uuid.UUID) error { return nil }
func (r *recordingStore) ForgetStaging(context.Context, uuid.UUID, string) error {
	return nil
}
func (r *recordingStore) AttachAccount(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return nil
}
func (r *recordingStore) AttachNode(context.Context, uuid.UUID, uuid.UUID) error    { return nil }
func (r *recordingStore) StoreCredentials(context.Context, uuid.UUID, []byte) error { return nil }
func (r *recordingStore) PrepareCredentials(_ context.Context, _ uuid.UUID, blob []byte) ([]byte, error) {
	return blob, nil
}

func testKeyring(t *testing.T) *crypto.Keyring {
	t.Helper()
	kr, err := crypto.NewKeyring(strings.Repeat("ab", 32), "")
	require.NoError(t, err)
	return kr
}

func validCreateInput() CreateMigrationInput {
	owner := uuid.New()
	return CreateMigrationInput{
		CreatedBy:      owner,
		ResellerID:     owner,
		SourceKind:     models.CpanelMigrationSourceRemote,
		SourceHost:     "cpanel.example.test",
		SourcePort:     2083,
		SourceUsername: "bob",
		SourceToken:    "SECRETTOKEN",
	}
}

// TestCreateSealsTheSourceToken: the token is the source account's password in
// effect. It must reach the row only as ciphertext, so a database dump or a
// stray log of the row cannot hand someone a live cPanel credential.
func TestCreateSealsTheSourceToken(t *testing.T) {
	store := &recordingStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})

	job, err := svc.Create(t.Context(), validCreateInput())
	require.NoError(t, err)
	require.NotNil(t, store.inserted)

	require.NotEmpty(t, store.inserted.SourceTokenEnc)
	require.NotContains(t, string(store.inserted.SourceTokenEnc), "SECRETTOKEN",
		"the token must never reach the row in clear")
	require.Equal(t, models.CpanelMigrationStatusPending, job.Status)
	require.Equal(t, models.CpanelMigrationPhaseValidating, job.Phase)
}

// TestCreateRefusesWithoutAKeyring: storing the token in clear because
// encryption is unconfigured is worse than refusing the job.
func TestCreateRefusesWithoutAKeyring(t *testing.T) {
	svc := NewMigrationService(MigrationDeps{Store: &recordingStore{}})
	_, err := svc.Create(t.Context(), validCreateInput())
	require.Error(t, err)
}

func TestCreateValidatesTheSource(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*CreateMigrationInput)
	}{
		{"no host", func(in *CreateMigrationInput) { in.SourceHost = "" }},
		{"no username", func(in *CreateMigrationInput) { in.SourceUsername = "" }},
		{"no token", func(in *CreateMigrationInput) { in.SourceToken = "" }},
		{"no creator", func(in *CreateMigrationInput) { in.CreatedBy = uuid.Nil }},
		{"unknown source kind", func(in *CreateMigrationInput) { in.SourceKind = "carrier-pigeon" }},
		{"port out of range", func(in *CreateMigrationInput) { in.SourcePort = 70000 }},
		{"port that is not cPanel's", func(in *CreateMigrationInput) { in.SourcePort = 22 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validCreateInput()
			tc.mutate(&in)
			store := &recordingStore{}
			svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})

			_, err := svc.Create(t.Context(), in)
			require.Error(t, err)
			require.Nil(t, store.inserted, "an invalid job must not be persisted")
		})
	}
}

// TestCreateAllowsAnUploadJobWithoutASource: an upload-source job has no
// remote host to name; the operator supplies the archive instead.
func TestCreateAllowsAnUploadJobWithoutASource(t *testing.T) {
	in := validCreateInput()
	in.SourceKind = models.CpanelMigrationSourceUpload
	in.SourceHost, in.SourceUsername, in.SourceToken = "", "", ""

	store := &recordingStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})

	_, err := svc.Create(t.Context(), in)
	require.NoError(t, err)
	require.NotNil(t, store.inserted)
	require.Empty(t, store.inserted.SourceTokenEnc, "an upload job has no source token to seal")
}

// TestCreatePerformsNoWork keeps job creation off the HTTP request's clock: a
// cPanel import runs for hours, so Create only persists and returns.
func TestCreatePerformsNoWork(t *testing.T) {
	src := &fakeSource{probe: okProbe()}
	store := &recordingStore{}
	svc := NewMigrationService(MigrationDeps{
		Store:   store,
		Keyring: testKeyring(t),
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			t.Fatal("Create must not construct a source client")
			return src, nil
		},
		Agent: func(context.Context, uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
			t.Fatal("Create must not dial a destination node")
			return nil, nil, nil
		},
	})

	_, err := svc.Create(t.Context(), validCreateInput())
	require.NoError(t, err)
	require.False(t, src.probe0, "Create must not reach the source")
}

// TestPreparingSourceRecordsTheBaselineBeforeTriggering: the snapshot of
// archives already in the account home is what lets polling tell this
// attempt's archive from one an earlier migration left behind. Losing it means
// silently fetching a stale backup and calling the migration a success.
func TestPreparingSourceRecordsTheBaselineBeforeTriggering(t *testing.T) {
	src := &fakeSource{backupReq: &BackupRequest{
		PID:              "12345",
		ExistingArchives: []string{"backup-9.1.2026_08-00-00_bob.tar.gz"},
	}}

	state, err := runPreparingSource(t.Context(), src)
	require.NoError(t, err)
	require.Equal(t, "12345", state.BackupPID)
	require.Equal(t, []string{"backup-9.1.2026_08-00-00_bob.tar.gz"}, state.BackupBaseline)
}

// TestPollArchiveReportsNotReadyWhileTheBackupBuilds: cPanel builds the
// tarball asynchronously and exposes no job-status call, so "not there yet" is
// the ordinary answer and must stay distinguishable from a failure.
func TestPollArchiveReportsNotReadyWhileTheBackupBuilds(t *testing.T) {
	src := &fakeSource{archiveErr: ErrBackupArchiveNotReady}

	_, err := pollBackupArchive(t.Context(), src, &BackupRequest{PID: "1"})
	require.ErrorIs(t, err, ErrBackupArchiveNotReady)
}

func TestPollArchiveReturnsTheArchiveOnceWritten(t *testing.T) {
	src := &fakeSource{archive: BackupArchive{Name: "backup-9.5.2026_11-02-33_bob.tar.gz", Size: 18814}}

	archive, err := pollBackupArchive(t.Context(), src, &BackupRequest{PID: "1"})
	require.NoError(t, err)
	require.Equal(t, "backup-9.5.2026_11-02-33_bob.tar.gz", archive.Name)
	require.Equal(t, int64(18814), archive.Size)
}

// TestNextPhaseFollowsTheDesignOrder pins the sequence a runner walks, and
// that an upload job skips preparing_source: it has no source to prepare.
func TestNextPhaseFollowsTheDesignOrder(t *testing.T) {
	remote := &models.CpanelMigration{SourceKind: models.CpanelMigrationSourceRemote}
	upload := &models.CpanelMigration{SourceKind: models.CpanelMigrationSourceUpload}

	require.Equal(t, models.CpanelMigrationPhasePreparingSource,
		nextPhase(remote, models.CpanelMigrationPhaseValidating))
	require.Equal(t, models.CpanelMigrationPhaseStaging,
		nextPhase(upload, models.CpanelMigrationPhaseValidating))
	require.Equal(t, models.CpanelMigrationPhaseStaging,
		nextPhase(remote, models.CpanelMigrationPhasePreparingSource))
	require.Equal(t, models.CpanelMigrationPhaseParsing,
		nextPhase(remote, models.CpanelMigrationPhaseStaging))
	require.Equal(t, models.CpanelMigrationPhaseAwaitingReview,
		nextPhase(remote, models.CpanelMigrationPhaseParsing))
}

// TestNextPhaseSkipsReviewWhenAutoApplyIsSet: auto_apply exists so an operator
// running many imports is not asked to confirm each one.
func TestNextPhaseSkipsReviewWhenAutoApplyIsSet(t *testing.T) {
	job := &models.CpanelMigration{SourceKind: models.CpanelMigrationSourceRemote, AutoApply: true}
	require.Equal(t, models.CpanelMigrationPhaseApplying,
		nextPhase(job, models.CpanelMigrationPhaseParsing))
}

func applyPlan() *MigrationPlan {
	return &MigrationPlan{
		Username:   "bob",
		MainDomain: "example.com",
		Domains: []DomainEntry{
			{Name: "example.com", Type: DomainMain, DocumentRoot: "public_html"},
			{Name: "shop.test", Type: DomainAddon, DocumentRoot: "public_html/shop"},
		},
		Databases: []DatabaseEntry{{Name: "bob_wp", Engine: "mysql"}},
		EmailAccounts: []EmailEntry{
			{Address: "bob@example.com"},
			{Address: "info@example.com"},
			{Address: "sales@shop.test"},
		},
	}
}

// TestApplyRequestMapsTheMainAccountMaildirToHomedirMail is the landmine the
// design records: a real cPanel archive puts the MAIN account's mail at
// homedir/mail/ directly, while every additional mailbox sits at
// homedir/mail/<domain>/<local>. The agent answers "skip" for a prefix it
// cannot find, and skip is not a failure, so a plan-builder that emits the
// per-domain path for the primary mailbox migrates the account with its main
// mailbox silently empty and reports success.
func TestApplyRequestMapsTheMainAccountMaildirToHomedirMail(t *testing.T) {
	req, err := buildApplyRequest("slot-1", "tenant-1", applyPlan(), applyCredentials())
	require.NoError(t, err)

	prefixes := map[string]string{}
	for _, mb := range req.GetMailboxes() {
		prefixes[mb.GetAddress()] = mb.GetArchivePrefix()
	}

	require.Equal(t, "homedir/mail", prefixes["bob@example.com"],
		"the main account's Maildir is at homedir/mail, not under a per-domain path")
	require.Equal(t, "homedir/mail/example.com/info", prefixes["info@example.com"])
	require.Equal(t, "homedir/mail/shop.test/sales", prefixes["sales@shop.test"])
}

func TestApplyRequestUsesCanonicalMailboxDestinations(t *testing.T) {
	for _, domain := range []string{"Example.COM.", "bücher.example", "Example。COM"} {
		t.Run(domain, func(t *testing.T) {
			plan := &MigrationPlan{Username: "bob", MainDomain: domain,
				EmailAccounts: []EmailEntry{{Address: "bob@" + domainKey(domain)}, {Address: "Info@" + domain}},
			}
			req, err := buildApplyRequest("slot", "tenant", plan, nil)
			require.NoError(t, err)
			require.Len(t, req.Mailboxes, 2)
			require.Equal(t, "bob@"+domainKey(domain), req.Mailboxes[0].Address)
			require.Equal(t, "homedir/mail", req.Mailboxes[0].ArchivePrefix)
			require.Equal(t, "info@"+domainKey(domain), req.Mailboxes[1].Address)
			require.Equal(t, "homedir/mail/"+domain+"/Info", req.Mailboxes[1].ArchivePrefix,
				"source paths must keep their archive spelling when destination names change")
			require.Equal(t, "Info@"+domain, plan.EmailAccounts[1].Address, "do not mutate the approved plan")
		})
	}
}

func TestApplyRequestMapsDocrootsRelativeToTheTenantHome(t *testing.T) {
	req, err := buildApplyRequest("slot-1", "tenant-1", applyPlan(), applyCredentials())
	require.NoError(t, err)

	roots := map[string]string{}
	for _, d := range req.GetDocroots() {
		roots[d.GetDestRel()] = d.GetArchivePrefix()
	}
	require.Equal(t, "homedir/public_html", roots["public_html"])
	require.Equal(t, "homedir/public_html/shop", roots["public_html/shop"])
	require.Equal(t, "tenant-1", req.GetTenantId())
	require.Equal(t, "slot-1", req.GetStagingId())
}

// TestApplyRequestPairsDumpsWithGeneratedCredentials: the dump is imported by
// the node's own client, which needs the credentials the importer minted for
// the new account rather than the source's.
func TestApplyRequestPairsDumpsWithGeneratedCredentials(t *testing.T) {
	creds := map[string]DatabaseCredential{
		"bob_wp": {Username: "bob_wp", Password: "generated"},
	}
	req, err := buildApplyRequest("slot-1", "tenant-1", applyPlan(), creds)
	require.NoError(t, err)

	require.Len(t, req.GetDatabases(), 1)
	db := req.GetDatabases()[0]
	require.Equal(t, "bob_wp", db.GetDatabase())
	require.Equal(t, "mysql/bob_wp.sql", db.GetArchivePath())
	require.Equal(t, "bob_wp", db.GetUsername())
	require.Equal(t, "generated", db.GetPassword())
}

// A database absent from the request cannot appear in the progress stream.
func TestApplyRequestRefusesADatabaseWithNoCredential(t *testing.T) {
	req, err := buildApplyRequest("slot-1", "tenant-1", applyPlan(), map[string]DatabaseCredential{})
	require.ErrorContains(t, err, "credential")
	require.Nil(t, req)
}

// TestApplyRequestDeduplicatesDocroots: cPanel points parked domains at the
// main document root, and extracting the same tree twice is wasted hours on a
// large account.
func TestApplyRequestDeduplicatesDocroots(t *testing.T) {
	plan := applyPlan()
	plan.Domains = append(plan.Domains, DomainEntry{
		Name: "parked.test", Type: DomainParked, DocumentRoot: "public_html",
	})

	req, err := buildApplyRequest("slot-1", "tenant-1", plan, applyCredentials())
	require.NoError(t, err)
	seen := map[string]int{}
	for _, d := range req.GetDocroots() {
		seen[d.GetDestRel()]++
	}
	require.Equal(t, 1, seen["public_html"])
}

// metadataStream is a fake ExtractMetadata stream.
type metadataStream struct {
	grpc.ClientStream
	chunks [][]byte
	err    error
	i      int
}

func (m *metadataStream) Recv() (*agentv1.MetadataChunk, error) {
	if m.i >= len(m.chunks) {
		if m.err != nil {
			return nil, m.err
		}
		return nil, io.EOF
	}
	chunk := m.chunks[m.i]
	m.i++
	return &agentv1.MetadataChunk{Data: chunk}, nil
}

func TestReadMetadataReassemblesTheStream(t *testing.T) {
	body, err := readMetadata(&metadataStream{chunks: [][]byte{[]byte("hel"), []byte("lo "), []byte("tar")}}, 1<<20)
	require.NoError(t, err)
	require.Equal(t, "hello tar", string(body))
}

// TestReadMetadataRefusesAnOversizeStream: the metadata tar is a few megabytes
// of configuration by design. A node that streams more than the cap has
// stopped honouring that contract, and buffering it would put the panel's
// memory at the mercy of a node.
func TestReadMetadataRefusesAnOversizeStream(t *testing.T) {
	_, err := readMetadata(&metadataStream{chunks: [][]byte{make([]byte, 64), make([]byte, 64)}}, 100)
	require.Error(t, err)
	require.Contains(t, err.Error(), "size")
}

func TestReadMetadataPropagatesAStreamFailure(t *testing.T) {
	_, err := readMetadata(&metadataStream{chunks: [][]byte{[]byte("x")}, err: errors.New("broken stream")}, 1<<20)
	require.Error(t, err)
	require.Contains(t, err.Error(), "broken stream")
}

// TestParsedPlanRoundTripsThroughJSON keeps plan_json a faithful record: the
// operator reviews it and the apply phase reads it back, so a field lost in
// serialisation is a resource silently not migrated.
func TestParsedPlanRoundTripsThroughJSON(t *testing.T) {
	raw, err := json.Marshal(applyPlan())
	require.NoError(t, err)

	var back MigrationPlan
	require.NoError(t, json.Unmarshal(raw, &back))
	require.Equal(t, applyPlan().Domains, back.Domains)
	require.Equal(t, applyPlan().EmailAccounts, back.EmailAccounts)
	require.Equal(t, applyPlan().Databases, back.Databases)
}

// TestRunParsingBuildsThePlanFromTheMetadataTar walks the parsing phase end to
// end on the document the node actually sends: cPanel's small config entries
// plus a zero-length entry per dump. The plan the operator reviews, and that
// the apply phase reads back, comes out of exactly this.
func TestRunParsingBuildsThePlanFromTheMetadataTar(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(name, body string) {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	write("cpmove-bob/cp/bob", "DNS=example.com\nCONTACTEMAIL=bob@example.com\n")
	write("cpmove-bob/userdata/main", "main_domain: example.com\n")
	write("cpmove-bob/mysql/bob_wp.sql", "")
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	// Split across chunk boundaries, the way a gRPC stream delivers it.
	body := buf.Bytes()
	stream := &metadataStream{chunks: [][]byte{body[:len(body)/2], body[len(body)/2:]}}

	plan, encoded, err := runParsing(stream)
	require.NoError(t, err)
	require.Equal(t, "example.com", plan.MainDomain)
	require.Len(t, plan.Databases, 1)
	require.Equal(t, "bob_wp", plan.Databases[0].Name)

	var back MigrationPlan
	require.NoError(t, json.Unmarshal(encoded, &back))
	require.Equal(t, plan.MainDomain, back.MainDomain,
		"plan_json is what the review screen and the apply phase read back")
}

func TestStagingUsesTheFTPServiceAndQualifiedLogin(t *testing.T) {
	src := &fakeSource{probe: okProbe()}
	agent := &fakeAgent{stageResp: &agentv1.StageArchiveResponse{StagingId: "slot"}}
	job := stagingJob()
	_, err := runStaging(t.Context(), job, src, agent, "secret")
	require.NoError(t, err)
	require.Equal(t, uint32(21), agent.staged.GetSourcePort())
	require.Equal(t, ftpUserForJob(job.ID)+"@example.com", agent.staged.GetFtpUsername())
}

func TestStagingRevokesWithAnIndependentBoundedContext(t *testing.T) {
	for _, phase := range []string{"fetch", "mint"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			src := &fakeSource{probe: okProbe(), onDelete: func(ctx context.Context) {
				require.NoError(t, ctx.Err(), "cancellation must not prevent revocation")
				deadline, ok := ctx.Deadline()
				require.True(t, ok, "cleanup must not hang indefinitely")
				require.WithinDuration(t, time.Now(), deadline, time.Minute)
			}}
			agent := &fakeAgent{stageErr: context.Canceled, onStage: func(context.Context) { cancel() }}
			if phase == "mint" {
				src.onAdd = func(context.Context) { cancel() }
				src.addErr = context.Canceled
			}
			_, err := runStaging(ctx, stagingJob(), src, agent, "secret")
			require.ErrorIs(t, err, context.Canceled)
			require.Len(t, src.deleted, 1, "an ambiguous mint failure still needs revocation")
		})
	}
}

func TestStagingRevokesDuringPanic(t *testing.T) {
	for _, phase := range []string{"fetch", "mint"} {
		t.Run(phase, func(t *testing.T) {
			src := &fakeSource{probe: okProbe()}
			agent := &fakeAgent{onStage: func(context.Context) { panic("fetch panic") }}
			if phase == "mint" {
				src.onAdd = func(context.Context) { panic("mint panic") }
			}
			require.Panics(t, func() { _, _ = runStaging(t.Context(), stagingJob(), src, agent, "secret") })
			require.Len(t, src.deleted, 1)
		})
	}
}

func TestStagingReportsRevokeFailuresAndRedactsThePassword(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	for _, fetchFails := range []bool{false, true} {
		t.Run(fmt.Sprint(fetchFails), func(t *testing.T) {
			revokeErr := errors.New("cannot revoke secret-password")
			src := &fakeSource{probe: okProbe(), deleteErr: revokeErr}
			agent := &fakeAgent{stageResp: &agentv1.StageArchiveResponse{StagingId: "slot"}}
			if fetchFails {
				agent.stageErr = errors.New("cannot fetch secret-password")
			}
			_, err := runStaging(t.Context(), stagingJob(), src, agent, "secret-password")
			require.ErrorIs(t, err, revokeErr)
			require.Contains(t, err.Error(), "revoke")
			if fetchFails {
				require.ErrorIs(t, err, agent.stageErr)
			}
			require.Contains(t, logs.String(), "revocation failed")
			require.NotContains(t, logs.String(), "secret-password")
			for cause := err; cause != nil; cause = errors.Unwrap(cause) {
				require.NotContains(t, cause.Error(), "secret-password")
			}
		})
	}
}

func TestSourceForRefusesAMissingKeyringAndRedactsFactoryErrors(t *testing.T) {
	kr := testKeyring(t)
	token := "source-token-secret"
	sealed, err := kr.Encrypt([]byte(token))
	require.NoError(t, err)
	job := &models.CpanelMigration{SourceKind: models.CpanelMigrationSourceRemote, SourceTokenEnc: sealed}
	svc := NewMigrationService(MigrationDeps{})
	require.NotPanics(t, func() { _, err = svc.SourceFor(job) })
	require.Error(t, err)
	factoryErr := errors.New("bad source " + token)
	svc = NewMigrationService(MigrationDeps{Keyring: kr, Source: func(got models.CpanelMigration, clear string) (SourceClient, error) {
		require.Equal(t, token, clear)
		require.Equal(t, sealed, got.SourceTokenEnc)
		return nil, factoryErr
	}})
	_, err = svc.SourceFor(job)
	require.ErrorIs(t, err, factoryErr)
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		require.NotContains(t, cause.Error(), token)
	}
	require.Equal(t, sealed, job.SourceTokenEnc)
}

func TestApplyRequestKeepsDefaultDocumentRoots(t *testing.T) {
	plan := applyPlan()
	plan.Domains[0].DocumentRoot = ""
	req, err := buildApplyRequest("slot-1", "tenant-1", plan, applyCredentials())
	require.NoError(t, err)
	require.Contains(t, req.Docroots, &agentv1.Docroot{ArchivePrefix: "homedir/public_html", DestRel: "public_html"})
}

func TestRunParsingRejectsExcessiveExpandedMetadata(t *testing.T) {
	body := buildArchive(t, map[string]string{"ignored": strings.Repeat("x", MetadataSizeLimit+1)})
	require.Less(t, len(body), MetadataSizeLimit)
	plan, encoded, err := runParsing(&metadataStream{chunks: [][]byte{body}})
	require.ErrorContains(t, err, "size limit")
	require.Nil(t, plan)
	require.Nil(t, encoded)
}

func TestRunParsingChecksTheGzipTrailer(t *testing.T) {
	body := buildArchive(t, map[string]string{"cp/bob": "DNS=example.com\n"})
	for _, corrupt := range [][]byte{body[:len(body)-4], append(append([]byte{}, body[:len(body)-8]...), make([]byte, 8)...)} {
		_, _, err := runParsing(&metadataStream{chunks: [][]byte{corrupt}})
		require.Error(t, err, "a complete tar prefix does not prove a complete metadata stream")
	}
}

func applyCredentials() map[string]DatabaseCredential {
	return map[string]DatabaseCredential{"bob_wp": {Username: "bob_wp", Password: "generated"}}
}

func TestApplyRequestRefusesUnsafeOrIncompleteWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*MigrationPlan, map[string]DatabaseCredential)
	}{
		{"absolute root", func(p *MigrationPlan, _ map[string]DatabaseCredential) { p.Domains[0].DocumentRoot = "/srv/www" }},
		{"traversal root", func(p *MigrationPlan, _ map[string]DatabaseCredential) {
			p.Domains[0].DocumentRoot = "public_html/../../etc"
		}},
		{"empty password", func(_ *MigrationPlan, c map[string]DatabaseCredential) {
			c["bob_wp"] = DatabaseCredential{Username: "bob_wp"}
		}},
		{"empty username", func(_ *MigrationPlan, c map[string]DatabaseCredential) {
			c["bob_wp"] = DatabaseCredential{Password: "secret"}
		}},
		{"unknown engine", func(p *MigrationPlan, _ map[string]DatabaseCredential) { p.Databases[0].Engine = "sqlite" }},
		{"mailbox without domain", func(p *MigrationPlan, _ map[string]DatabaseCredential) { p.EmailAccounts[1].Address = "info" }},
		{"mailbox traversal", func(p *MigrationPlan, _ map[string]DatabaseCredential) {
			p.EmailAccounts[1].Address = "../bob@example.com"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, creds := applyPlan(), applyCredentials()
			tc.mutate(plan, creds)
			req, err := buildApplyRequest("slot-1", "tenant-1", plan, creds)
			require.Error(t, err)
			require.Nil(t, req)
		})
	}
	for _, ids := range [][2]string{{"", "tenant-1"}, {"slot-1", ""}} {
		req, err := buildApplyRequest(ids[0], ids[1], applyPlan(), applyCredentials())
		require.Error(t, err)
		require.Nil(t, req)
	}
}

func TestApplyRequestNormalizesEquivalentRoots(t *testing.T) {
	plan := applyPlan()
	plan.Domains = append(plan.Domains, DomainEntry{DocumentRoot: "./public_html/"})
	req, err := buildApplyRequest("slot-1", "tenant-1", plan, applyCredentials())
	require.NoError(t, err)
	require.Len(t, req.Docroots, 2)
}

func TestRunParsingCarriesTheSystemMailboxIntoApply(t *testing.T) {
	body := buildArchive(t, map[string]string{
		"cp/bob":                         "DNS=example.com\n",
		"homedir/etc/example.com/passwd": "info:x:1:1::/home/bob/mail/example.com/info:/bin/false\n",
	})
	plan, _, err := runParsing(&metadataStream{chunks: [][]byte{body}})
	require.NoError(t, err)
	req, err := buildApplyRequest("slot", "tenant", plan, nil)
	require.NoError(t, err)
	prefixes := map[string]string{}
	for _, mailbox := range req.Mailboxes {
		prefixes[mailbox.Address] = mailbox.ArchivePrefix
	}
	require.Equal(t, "homedir/mail", prefixes["bob@example.com"])
	require.Equal(t, "homedir/mail/example.com/info", prefixes["info@example.com"])
}

func TestRunParsingPreservesThePostgresDumpEngine(t *testing.T) {
	body := buildArchive(t, map[string]string{
		"cp/bob":           "DNS=example.com\n",
		"psql/bob_app.sql": "",
	})
	plan, _, err := runParsing(&metadataStream{chunks: [][]byte{body}})
	require.NoError(t, err)
	require.Equal(t, []DatabaseEntry{{Name: "bob_app", Engine: "postgresql"}}, plan.Databases)
	req, err := buildApplyRequest("slot", "tenant", plan, map[string]DatabaseCredential{"bob_app": {Username: "bob_app", Password: "generated"}})
	require.NoError(t, err)
	require.Len(t, req.Databases, 1)
	require.Equal(t, "psql/bob_app.sql", req.Databases[0].ArchivePath)
	require.Equal(t, "postgresql", req.Databases[0].Engine)
}

func TestApplyRequestRefusesAmbiguousDatabaseCredentials(t *testing.T) {
	plan := applyPlan()
	plan.Databases = append(plan.Databases, DatabaseEntry{Name: "bob_wp", Engine: "postgresql"})
	req, err := buildApplyRequest("slot", "tenant", plan, applyCredentials())
	require.ErrorContains(t, err, "more than one engine")
	require.Nil(t, req)
}

func importedResult() *ImportResult {
	id := uuid.New()
	return &ImportResult{
		Apply:     true,
		AccountID: &id,
		Actions:   []Action{{Kind: "account", Name: "bob", Status: "create"}},
		Credentials: []Credential{
			{Kind: "account", Identity: "bob", Password: "account-secret"},
			{Kind: "database", Identity: "bob_wp", Password: "db-secret"},
			{Kind: "mailbox", Identity: "info@example.com", Password: "mail-secret"},
		},
		Warnings: []string{},
		Summary:  map[string]int{"create": 1},
	}
}

// TestResultJSONCarriesNoPlaintextSecrets: result_json is the operator-facing
// record of the run and is read back on every job view. Generated passwords
// live in credentials_enc, sealed and revealed exactly once; a copy left in
// result_json would survive that reveal and defeat it entirely.
func TestResultJSONCarriesNoPlaintextSecrets(t *testing.T) {
	encoded, err := encodeResultWithoutSecrets(importedResult())
	require.NoError(t, err)

	body := string(encoded)
	for _, secret := range []string{"account-secret", "db-secret", "mail-secret"} {
		require.NotContains(t, body, secret, "a generated password must not reach result_json")
	}
	// The run's shape still has to survive, or the operator loses the record.
	require.Contains(t, body, "bob")
	require.Contains(t, body, "create")
}

// TestDatabaseCredentialsFromResult pairs each migrated database with the
// credentials the importer minted for it. The node imports the dump under
// these, because the source's credentials do not exist on this fleet.
func TestDatabaseCredentialsFromResult(t *testing.T) {
	creds := databaseCredentialsFrom(importedResult())

	require.Len(t, creds, 1, "only database credentials belong in a dump import")
	require.Equal(t, DatabaseCredential{Username: "bob_wp", Password: "db-secret"}, creds["bob_wp"])
	require.NotContains(t, creds, "bob", "the account password is not a database credential")
	require.NotContains(t, creds, "info@example.com", "a mailbox password is not a database credential")
}

// applyStream is a fake ApplyData progress stream.
type applyStream struct {
	grpc.ClientStream
	msgs []*agentv1.ApplyProgress
	err  error
	i    int
}

func (a *applyStream) Recv() (*agentv1.ApplyProgress, error) {
	if a.i >= len(a.msgs) {
		if a.err != nil {
			return nil, a.err
		}
		return nil, io.EOF
	}
	m := a.msgs[a.i]
	a.i++
	return m, nil
}

// TestTransferSurfacesASkippedDocroot is the failure that otherwise reads as
// success. The agent reports "skip" for a document root whose prefix matches
// nothing in the archive, which means the plan and the archive disagree about
// where the account's files live. Recording that as a plain result would hand
// the operator an empty document root and call the migration done.
func TestTransferSurfacesASkippedDocroot(t *testing.T) {
	stream := &applyStream{msgs: []*agentv1.ApplyProgress{
		{Kind: "docroot", Name: "public_html", Status: "skip", Detail: "no files under this prefix"},
		{Kind: "database", Name: "bob_wp", Status: "ok"},
	}}

	outcome, err := collectApplyProgress(stream)
	require.NoError(t, err)
	require.Len(t, outcome.Actions, 2)
	require.True(t, outcome.HasProblems, "a skipped document root must not read as a clean run")
	require.Contains(t, outcome.Problems[0], "public_html")
}

func TestTransferRecordsAFailedResourceWithoutStopping(t *testing.T) {
	stream := &applyStream{msgs: []*agentv1.ApplyProgress{
		{Kind: "database", Name: "bob_wp", Status: "error", Detail: "the client rejected the dump"},
		{Kind: "mailbox", Name: "info@example.com", Status: "ok"},
	}}

	outcome, err := collectApplyProgress(stream)
	require.NoError(t, err)
	require.Len(t, outcome.Actions, 2, "one bad resource must not strand the rest of the account")
	require.True(t, outcome.HasProblems)
}

// TestTransferTreatsASkippedMailboxAsOrdinary: an account whose mail was never
// used has no Maildir, which is not a problem to escalate.
func TestTransferTreatsASkippedMailboxAsOrdinary(t *testing.T) {
	stream := &applyStream{msgs: []*agentv1.ApplyProgress{
		{Kind: "mailbox", Name: "unused@example.com", Status: "skip"},
	}}

	outcome, err := collectApplyProgress(stream)
	require.NoError(t, err)
	require.False(t, outcome.HasProblems, "an unused mailbox is ordinary, not a defect")
}

func TestTransferPropagatesABrokenStream(t *testing.T) {
	stream := &applyStream{err: errors.New("stream broke")}
	_, err := collectApplyProgress(stream)
	require.Error(t, err)
	require.Contains(t, err.Error(), "stream broke")
}

// TestDiscardStagingReportsAnUnimplementedAgent: a node too old to implement
// DiscardStaging has not released the slot, which holds a whole account backup
// until its TTL lapses. Reporting that as released hides the disk it holds;
// the callers log the error and carry on.
func TestDiscardStagingReportsAnUnimplementedAgent(t *testing.T) {
	err := interpretDiscardError(status.Error(codes.Unimplemented, "not implemented"))
	require.Error(t, err)
}

// TestDiscardStagingToleratesAnAlreadySweptSlot: the node's hourly sweep may
// have reclaimed the slot before the job got to it, which is the system
// working rather than a failure.
func TestDiscardStagingToleratesAnAlreadySweptSlot(t *testing.T) {
	require.NoError(t, interpretDiscardError(status.Error(codes.NotFound, "unknown staging id")))
}

func TestDiscardStagingReportsARealFailure(t *testing.T) {
	require.Error(t, interpretDiscardError(status.Error(codes.Internal, "disk on fire")))
}

// TestStageErrorsAreClassifiedForTheRunner: the agent's status codes carry
// different recoveries, and a runner that retried a fatal one would hammer a
// source, while one that gave up on a routine NotFound would fail jobs an
// agent restart makes recoverable.
func TestStageErrorsAreClassifiedForTheRunner(t *testing.T) {
	for _, tc := range []struct {
		code      codes.Code
		retryable bool
		restage   bool
	}{
		{codes.NotFound, false, true},            // slot gone after an agent restart
		{codes.Unavailable, true, false},         // broken client stream
		{codes.FailedPrecondition, false, false}, // expired/held slot, or no such tenant
		{codes.PermissionDenied, false, false},
		{codes.ResourceExhausted, false, false},
		{codes.InvalidArgument, false, false},
		{codes.Internal, false, false},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			class := classifyAgentError(status.Error(tc.code, "x"))
			require.Equal(t, tc.retryable, class.Retryable)
			require.Equal(t, tc.restage, class.Restage)
		})
	}
}

// TestAgentCancellationIsNotAServiceFault: a client that hangs up must not be
// recorded as the node failing.
func TestAgentCancellationIsNotAServiceFault(t *testing.T) {
	class := classifyAgentError(context.Canceled)
	require.False(t, class.Fatal, "a cancelled job is not a node defect")
}

// fakeStore records what a phase persisted, so the dispatcher's contract can
// be tested without a database.
type fakeStore struct {
	recordingStore
	phase         string
	failed        string
	succeeded     bool
	planJSON      []byte
	resultJSON    []byte
	sourceState   *models.CpanelSourceState
	archiveName   string
	stagingID     string
	archiveBytes  int64
	accountID     *uuid.UUID
	nodeID        *uuid.UUID
	credentials   []byte
	phaseCalls    int
	sourceCleared bool
	forgotten     string
}

func (f *fakeStore) ForgetStaging(_ context.Context, _ uuid.UUID, stagingID string) error {
	f.forgotten = stagingID
	return nil
}

func (f *fakeStore) UpdatePhase(_ context.Context, _ uuid.UUID, phase string) error {
	f.phase = phase
	f.phaseCalls++
	return nil
}
func (f *fakeStore) MarkFailed(_ context.Context, _ uuid.UUID, reason string) error {
	f.failed = reason
	return nil
}
func (f *fakeStore) MarkSucceeded(context.Context, uuid.UUID) error { f.succeeded = true; return nil }
func (f *fakeStore) AttachPlan(_ context.Context, _ uuid.UUID, p json.RawMessage) error {
	f.planJSON = p
	return nil
}
func (f *fakeStore) AttachResult(_ context.Context, _ uuid.UUID, r json.RawMessage) error {
	f.resultJSON = r
	return nil
}
func (f *fakeStore) AttachSourceState(_ context.Context, _ uuid.UUID, s models.CpanelSourceState) error {
	f.sourceState = &s
	return nil
}
func (f *fakeStore) AttachArchiveName(_ context.Context, _ uuid.UUID, n string) error {
	f.archiveName = n
	return nil
}
func (f *fakeStore) AttachStaging(_ context.Context, _ uuid.UUID, id string, bytes int64) error {
	f.stagingID = id
	f.archiveBytes = bytes
	return nil
}
func (f *fakeStore) RewindStaging(ctx context.Context, id uuid.UUID) error {
	f.stagingID = ""
	f.archiveBytes = 0
	return f.UpdatePhase(ctx, id, models.CpanelMigrationPhaseStaging)
}
func (f *fakeStore) AttachAccount(_ context.Context, _ uuid.UUID, accountID, nodeID uuid.UUID) error {
	f.accountID = &accountID
	f.nodeID = &nodeID
	return nil
}
func (f *fakeStore) AttachNode(_ context.Context, _ uuid.UUID, nodeID uuid.UUID) error {
	f.nodeID = &nodeID
	return nil
}
func (f *fakeStore) StoreCredentials(_ context.Context, _ uuid.UUID, blob []byte) error {
	f.credentials = blob
	return nil
}

func (f *fakeStore) ClearSourceCredentials(context.Context, uuid.UUID) error {
	f.sourceCleared = true
	return nil
}

func TestTerminalJobRetriesSourceCleanup(t *testing.T) {
	store := &fakeStore{}
	source := &fakeSource{deleteErr: errors.New("source unavailable")}
	job := &models.CpanelMigration{ID: uuid.New(), Status: models.CpanelMigrationStatusCanceled,
		SourceKind: models.CpanelMigrationSourceRemote, SourceTokenEnc: sealedToken(t),
		SourceState: models.CpanelSourceState{FTPUser: "fetch-in-flight"}}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t),
		Source: func(models.CpanelMigration, string) (SourceClient, error) { return source, nil },
	})
	require.ErrorContains(t, svc.RunPhase(t.Context(), job), "source unavailable")
	require.False(t, store.sourceCleared)
	source.deleteErr = nil
	require.NoError(t, svc.RunPhase(t.Context(), job))
	require.True(t, store.sourceCleared)
	require.Equal(t, []string{"fetch-in-flight", "fetch-in-flight"}, source.deleted)
	require.Zero(t, store.phaseCalls)
	require.Empty(t, store.failed)
	require.False(t, store.succeeded)
}

// TestRunPhaseAdvancesExactlyOnePhase is what makes a reclaim safe. The runner
// calls RunPhase repeatedly; if one call walked several phases, a panel that
// died mid-call would leave the row naming a phase that had already half run.
func TestRunPhaseAdvancesExactlyOnePhase(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})
	job := &models.CpanelMigration{
		ID: uuid.New(), SourceKind: models.CpanelMigrationSourceUpload,
		Status: models.CpanelMigrationStatusRunning,
		Phase:  models.CpanelMigrationPhaseValidating,
	}

	require.NoError(t, svc.RunPhase(t.Context(), job))
	require.Equal(t, 1, store.phaseCalls, "one call advances one phase")
	require.Equal(t, models.CpanelMigrationPhaseStaging, store.phase,
		"an upload job has no source to prepare")
}

// TestRunPhaseWaitsForTheOperatorAtReview: awaiting_review exists so an
// operator sees the parsed plan before an account is provisioned. Advancing
// past it on a tick would provision without consent.
func TestRunPhaseWaitsForTheOperatorAtReview(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})
	job := &models.CpanelMigration{
		ID: uuid.New(), SourceKind: models.CpanelMigrationSourceRemote,
		Status: models.CpanelMigrationStatusRunning,
		Phase:  models.CpanelMigrationPhaseAwaitingReview,
	}

	require.NoError(t, svc.RunPhase(t.Context(), job))
	require.Zero(t, store.phaseCalls, "the operator's confirmation is what leaves this phase")
}

// TestRunPhaseRefusesATerminalJob: a finished job has had its source token
// wiped and its credential revoked; running a phase on it would act on state
// that no longer exists.
func TestRunPhaseRefusesATerminalJob(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})
	job := &models.CpanelMigration{
		ID: uuid.New(), Status: models.CpanelMigrationStatusSuccess,
		Phase: models.CpanelMigrationPhaseCompleted,
	}

	require.Error(t, svc.RunPhase(t.Context(), job))
	require.Zero(t, store.phaseCalls)
}

// TestRunPhaseRecordsAFailureWithoutDiscardingThePlan: the operator needs the
// parsed plan to understand what failed and to retry. Wiping it on the way to
// a failed status throws away the only record of what the run intended.
func TestRunPhaseRecordsAFailureWithoutDiscardingThePlan(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{
		Store: store, Keyring: testKeyring(t),
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			return nil, errors.New("the source refused the token")
		},
	})
	job := &models.CpanelMigration{
		ID: uuid.New(), SourceKind: models.CpanelMigrationSourceRemote,
		Status: models.CpanelMigrationStatusRunning,
		Phase:  models.CpanelMigrationPhaseValidating,
		// A retry after review already has a plan on the row.
		PlanJSON:       json.RawMessage(`{"username":"bob"}`),
		SourceTokenEnc: sealedToken(t),
	}

	err := svc.RunPhase(t.Context(), job)
	require.Error(t, err)
	require.Contains(t, store.failed, "refused")
	require.Nil(t, store.planJSON, "a failure must not overwrite plan_json")
	require.Zero(t, store.phaseCalls, "a failed phase does not advance")
}

func sealedToken(t *testing.T) []byte {
	t.Helper()
	sealed, err := testKeyring(t).Encrypt([]byte("TOKEN"))
	require.NoError(t, err)
	return sealed
}
