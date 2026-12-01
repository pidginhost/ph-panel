package cpanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// TestTenantIDIsDerivedFromTheJob pins the identity the node's staging slot is
// labelled with. It has to be settled before the archive is fetched and it has
// to survive a reclaim, because a slot opened for one tenant can never be
// applied to another.
func TestTenantIDIsDerivedFromTheJob(t *testing.T) {
	job := uuid.New()
	first := TenantIDForJob(job)

	require.Equal(t, first, TenantIDForJob(job), "a reclaimed attempt must derive the same tenant")
	require.NotEqual(t, job, first, "the tenant id is its own identity, not the job's")
	require.NotEqual(t, first, TenantIDForJob(uuid.New()), "two jobs must not share a tenant")
	require.NotEqual(t, uuid.Nil, first)
}

func TestPhaseErrorBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		quiet bool
	}{
		{"nested waiting", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", ErrPhaseNotReady)), true},
		{"joined cancellation", errors.Join(context.Canceled, status.Error(codes.PermissionDenied, "denied")), false},
		{"grpc cancellation", status.Error(codes.Canceled, "caller stopped"), false},
		{"grpc deadline", status.Error(codes.DeadlineExceeded, "deadline"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{}
			svc := NewMigrationService(MigrationDeps{Store: store})
			err := svc.interpretPhaseError(context.Background(), nodeJob(models.CpanelMigrationPhaseParsing), tc.err)
			if tc.quiet {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.err)
			}
			require.Empty(t, store.failed)
			require.Zero(t, store.phaseCalls)
		})
	}
}

type failedResultStore struct {
	MigrationStore
	err error
}

func (s *failedResultStore) AttachResult(ctx context.Context, id uuid.UUID, result json.RawMessage) error {
	if s.err != nil {
		return s.err
	}
	return s.MigrationStore.AttachResult(ctx, id, result)
}

func TestApplyingRecoversAfterResultWriteFails(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cleanupJdoe(t, db)
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	ctx := context.Background()
	jobs := repo.NewCpanelMigrationRepo(db)
	plan := &MigrationPlan{Username: "jdoe", MainDomain: "example.com", Databases: []DatabaseEntry{{Name: "jdoe_db", Engine: "mysql"}}}
	encoded, err := json.Marshal(plan)
	require.NoError(t, err)
	job := &models.CpanelMigration{CreatedBy: owner, ResellerID: owner, NodeID: &node, SourceKind: models.CpanelMigrationSourceUpload, Phase: models.CpanelMigrationPhaseApplying, Status: models.CpanelMigrationStatusRunning}
	require.NoError(t, jobs.Insert(ctx, job))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM cpanel_migrations WHERE id=$1`, job.ID)
		require.NoError(t, err)
	})
	require.NoError(t, jobs.AttachPlan(ctx, job.ID, encoded))
	job.PlanJSON = encoded
	store := &failedResultStore{MigrationStore: jobs, err: errors.New("result write interrupted")}
	events := service.NewEventDispatcher()
	var pushedPasswords []string
	events.On(service.EventDatabaseCreated, func(_ context.Context, event service.Event) {
		pushedPasswords = append(pushedPasswords, event.DatabasePassword)
	})
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Importer: NewImporter(db, events, service.NewDomainNamePolicy(db, nil))})
	require.ErrorContains(t, svc.importAccount(ctx, job), "result write interrupted")
	account, err := repo.NewAccountRepo(db).FindByID(ctx, TenantIDForJob(job.ID))
	require.NoError(t, err)
	require.NotNil(t, account)
	job, err = jobs.FindByID(ctx, job.ID)
	require.NoError(t, err)
	require.Nil(t, job.AccountID)
	sealed := append([]byte(nil), job.CredentialsEnc...)
	store.err = nil
	require.NoError(t, svc.importAccount(ctx, job))
	require.Equal(t, account.ID, *job.AccountID)
	stored, err := jobs.FindByID(ctx, job.ID)
	require.NoError(t, err)
	require.Equal(t, sealed, stored.CredentialsEnc, "a reclaim must keep the passwords already used to provision resources")
	credentials, err := svc.unsealCredentials(stored.CredentialsEnc)
	require.NoError(t, err)
	for _, credential := range credentials {
		require.NotContains(t, string(stored.ResultJSON), credential.Password)
	}
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, account.ID))
	require.Len(t, pushedPasswords, 2, "reclaims must redeliver provisioning that may have been interrupted")
	require.NotEmpty(t, pushedPasswords[0])
	require.Equal(t, pushedPasswords[0], pushedPasswords[1])
}

func TestPinnedAccountCollisionRollsBackUser(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cleanupJdoe(t, db)
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	ctx := context.Background()
	svc := service.NewAccountService(db, nil, service.NewEventDispatcher())
	id := uuid.New()
	input := service.CreateAccountInput{AccountID: &id, Username: "jdoe", Email: "jdoe@example.com", Password: "secret", ResellerID: owner, NodeID: &node}
	account, _, err := svc.CreateAccount(ctx, input)
	require.NoError(t, err)
	input.Username = "collision_" + uuid.NewString()[:8]
	input.Email = input.Username + "@example.com"
	t.Cleanup(func() { cleanupTestUser(t, db, input.Username) })
	_, _, err = svc.CreateAccount(ctx, input)
	require.Error(t, err)
	require.Zero(t, countRows(t, db, `SELECT count(*) FROM users WHERE username=$1`, input.Username))
	existing, err := repo.NewAccountRepo(db).FindByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, account.UserID, existing.UserID)
}

func TestImporterResumesAfterAccountCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openImportTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cleanupJdoe(t, db)
	owner, node, cleanup := seedImportOwnerAndNode(t, db)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := true
	events := service.NewEventDispatcher()
	events.On(service.EventAccountCreated, func(context.Context, service.Event) {
		if first {
			cancel()
		}
	})
	im := NewImporter(db, events, service.NewDomainNamePolicy(db, nil))
	im.genPassword = func() (string, error) { t.Fatal("a reclaim must use prepared passwords"); return "", nil }
	id := TenantIDForJob(uuid.New())
	plan := &MigrationPlan{Username: "jdoe", MainDomain: "example.com", Databases: []DatabaseEntry{{Name: "jdoe_db", Engine: "mysql"}}}
	opts := ImportOptions{ResellerID: owner, NodeID: &node, AccountID: &id, Apply: true,
		Credentials: []Credential{{Kind: "account", Identity: "jdoe", Password: "account-password"}, {Kind: "database", Identity: "jdoe_db", Password: "database-password"}},
	}
	_, err := im.Import(ctx, plan, opts)
	require.ErrorIs(t, err, context.Canceled)
	account, err := im.accounts.FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, account)
	require.Zero(t, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, id))
	first = false
	result, err := im.Import(t.Context(), plan, opts)
	require.NoError(t, err)
	require.Equal(t, id, *result.AccountID)
	require.Equal(t, 1, countRows(t, db, `SELECT count(*) FROM databases WHERE account_id=$1`, id))
	unrelated := uuid.New()
	opts.AccountID = &unrelated
	_, err = im.Import(t.Context(), plan, opts)
	require.ErrorContains(t, err, "does not belong to this import")
}

func TestTransferAfterCredentialReveal(t *testing.T) {
	for _, sealed := range []bool{false, true} {
		t.Run(fmt.Sprint(sealed), func(t *testing.T) {
			store := &fakeStore{}
			password := "private-database-password"
			agent := &applyClient{applyMsgs: []*agentv1.ApplyProgress{{Kind: "database", Name: "jdoe_db", Status: "ok", Detail: "used " + password}}}
			job := nodeJob(models.CpanelMigrationPhaseTransferring)
			tenant := TenantIDForJob(job.ID)
			job.AccountID = &tenant
			job.PlanJSON = []byte(`{"databases":[{"name":"jdoe_db","engine":"mysql"}]}`)
			reads := 0
			svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent),
				DatabaseCredentials: func(_ context.Context, node, account uuid.UUID, databases []DatabaseEntry) (map[string]DatabaseCredential, error) {
					reads++
					require.Equal(t, *job.NodeID, node)
					require.Equal(t, tenant, account)
					require.Len(t, databases, 1)
					require.Equal(t, "jdoe_db", databases[0].Name)
					return map[string]DatabaseCredential{"jdoe_db": {Username: "jdoe_db", Password: password}}, nil
				},
			})
			if sealed {
				var err error
				job.CredentialsEnc, err = svc.sealCredentials([]Credential{{Kind: "database", Identity: "jdoe_db", Password: password}})
				require.NoError(t, err)
			}
			require.NoError(t, svc.RunPhase(t.Context(), job))
			require.Equal(t, models.CpanelMigrationPhaseCompleted, store.phase)
			require.Equal(t, password, agent.applyReq.Databases[0].Password)
			require.NotContains(t, string(store.resultJSON), password)
			if sealed {
				require.Zero(t, reads)
			} else {
				require.Equal(t, 1, reads)
			}
		})
	}
}

type failedRewindStore struct{ fakeStore }

func (s *failedRewindStore) RewindStaging(context.Context, uuid.UUID) error {
	return errors.New("rewind write failed")
}

func TestFailedRewindLeavesTheJobRetryable(t *testing.T) {
	store := &failedRewindStore{fakeStore: fakeStore{stagingID: "slot-1", phase: models.CpanelMigrationPhaseParsing}}
	svc := NewMigrationService(MigrationDeps{Store: store})
	err := svc.interpretPhaseError(t.Context(), nodeJob(models.CpanelMigrationPhaseParsing), status.Error(codes.NotFound, "slot lost"))
	require.ErrorContains(t, err, "rewind write failed")
	require.Empty(t, store.failed)
	require.Equal(t, "slot-1", store.stagingID)
	require.Equal(t, models.CpanelMigrationPhaseParsing, store.phase)
}

func TestStagingRecordsCleanupBeforeMinting(t *testing.T) {
	for _, size := range []uint64{100, math.MaxUint64} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			store := &fakeStore{}
			job := nodeJob(models.CpanelMigrationPhaseStaging)
			job.SourceTokenEnc = sealedToken(t)
			job.SourceState.ArchiveName = "backup.tar.gz"
			source := &fakeSource{probe: okProbe()}
			source.onAdd = func(context.Context) {
				require.NotNil(t, store.sourceState)
				require.Equal(t, ftpUserForJob(job.ID), store.sourceState.FTPUser)
			}
			agent := &fakeAgent{stageResp: &agentv1.StageArchiveResponse{StagingId: "new-slot", ArchiveBytes: size}}
			svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent),
				Source: func(models.CpanelMigration, string) (SourceClient, error) { return source, nil },
			})
			err := svc.phaseStaging(t.Context(), job)
			if size == math.MaxUint64 {
				require.ErrorContains(t, err, "invalid archive size")
				require.Empty(t, store.stagingID)
			} else {
				require.NoError(t, err)
				require.Equal(t, "new-slot", store.stagingID)
				require.Equal(t, int64(100), store.archiveBytes)
			}
			require.Empty(t, store.sourceState.FTPUser)
			require.Equal(t, []string{ftpUserForJob(job.ID)}, source.deleted)
		})
	}
}

func TestFailedRevocationKeepsTheJobRecoverable(t *testing.T) {
	store := &fakeStore{}
	source := &fakeSource{deleteErr: errors.New("source unavailable")}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t),
		Source: func(models.CpanelMigration, string) (SourceClient, error) { return source, nil },
	})
	job := nodeJob(models.CpanelMigrationPhaseStaging)
	job.SourceTokenEnc = sealedToken(t)
	job.SourceState.FTPUser = ftpUserForJob(job.ID)
	require.ErrorContains(t, svc.FailPhase(t.Context(), job, "phase panicked"), "source unavailable")
	require.Empty(t, store.failed)
	source.deleteErr = nil
	require.NoError(t, svc.FailPhase(t.Context(), job, "phase panicked"))
	require.Equal(t, "phase panicked", store.failed)
}

func TestAutomaticPlacementIsPinnedBeforeStaging(t *testing.T) {
	store := &fakeStore{}
	allowed := []uuid.UUID{uuid.New()}
	job := &models.CpanelMigration{ID: uuid.New(), ResellerID: uuid.New()}
	calls := 0
	svc := NewMigrationService(MigrationDeps{Store: store,
		Allocation: func(_ context.Context, id uuid.UUID) ([]uuid.UUID, error) {
			require.Equal(t, job.ResellerID, id)
			return allowed, nil
		},
		Placement: func(_ context.Context, _ *uuid.UUID, nodes []uuid.UUID) (uuid.UUID, error) {
			require.Equal(t, allowed, nodes)
			calls++
			return nodes[0], nil
		},
		Nodes: func(_ context.Context, id uuid.UUID) (*models.Node, error) {
			return &models.Node{ID: id, NodeType: models.NodeTypeHosting}, nil
		},
	})
	require.NoError(t, svc.ensureDestinationNode(t.Context(), job))
	require.Equal(t, allowed[0], *job.NodeID)
	require.Equal(t, job.NodeID, store.nodeID, "placement must be persisted before fetching")
	require.NoError(t, svc.ensureDestinationNode(t.Context(), job))
	require.Equal(t, 1, calls, "a reclaim must use the node that owns the staging slot")
}

// A placement that names a DNS-only node is refused before the job records it.
func TestAutomaticPlacementRefusesDNSOnlyNode(t *testing.T) {
	store := &fakeStore{}
	job := &models.CpanelMigration{ID: uuid.New(), ResellerID: uuid.New()}
	svc := NewMigrationService(MigrationDeps{Store: store,
		Placement: func(context.Context, *uuid.UUID, []uuid.UUID) (uuid.UUID, error) {
			return uuid.New(), nil
		},
		Nodes: func(_ context.Context, id uuid.UUID) (*models.Node, error) {
			return &models.Node{ID: id, NodeType: models.NodeTypeDNSOnly}, nil
		},
	})
	require.ErrorIs(t, svc.ensureDestinationNode(t.Context(), job), models.ErrNodeDNSOnly)
	require.Nil(t, job.NodeID)
	require.Nil(t, store.nodeID, "a DNS-only node must not be attached to the job")
}

// TestBackupStillBuildingDoesNotFailTheJob is the difference between an import
// that works and one that never gets past its first tick. A cPanel full backup
// takes as long as the account is big, and the poll's "not there yet" is the
// ordinary answer rather than a failure.
func TestBackupStillBuildingDoesNotFailTheJob(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{
		Store:   store,
		Keyring: testKeyring(t),
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			return &fakeSource{probe: okProbe(), archiveErr: ErrBackupArchiveNotReady}, nil
		},
	})
	job := &models.CpanelMigration{
		ID:             uuid.New(),
		SourceKind:     models.CpanelMigrationSourceRemote,
		SourceTokenEnc: sealedToken(t),
		Status:         models.CpanelMigrationStatusRunning,
		Phase:          models.CpanelMigrationPhasePreparingSource,
		SourceState:    models.CpanelSourceState{BackupPID: "1234"},
	}

	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Empty(t, store.failed, "a backup that is still building is not a failed import")
	require.Zero(t, store.phaseCalls, "the job stays in preparing_source until the archive appears")
	require.False(t, store.succeeded)
}

// TestUploadJobWaitsInStagingForItsArchive keeps an upload-source job alive
// while the operator uploads. It never calls StageArchive, so the only thing
// that moves it on is an archive arriving.
func TestUploadJobWaitsInStagingForItsArchive(t *testing.T) {
	store := &fakeStore{}
	agent := &uploadingAgent{slotID: "slot-1", staged: []byte("archive")}
	svc := uploadService(t, agent, store)
	job := uploadJob()

	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Empty(t, store.failed)
	require.Zero(t, store.phaseCalls)

	// Physical bytes are not acceptance: only a successful final range can advance.
	job.StagingID = "slot-1"
	job.ArchiveBytes = int64(len(agent.staged))
	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Zero(t, store.phaseCalls)
	_, err := svc.UploadArchiveRange(t.Context(), job, bytes.NewReader(agent.staged), ArchiveRange{End: job.ArchiveBytes, Total: job.ArchiveBytes})
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseParsing, job.Phase)
}

// discardingAgent answers every call this test needs with a fixed error.
type discardingAgent struct {
	agentv1.MigrationServiceClient
	err           error
	discarded     string
	discardTenant string
	discardErr    error
	discardCtx    context.Context
}

func (d *discardingAgent) ExtractMetadata(context.Context, *agentv1.ExtractMetadataRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[agentv1.MetadataChunk], error) {
	return nil, d.err
}

func (d *discardingAgent) DiscardStaging(ctx context.Context, req *agentv1.DiscardStagingRequest, _ ...grpc.CallOption) (*agentv1.DiscardStagingResponse, error) {
	d.discardCtx = ctx
	d.discarded = req.GetStagingId()
	d.discardTenant = req.GetTenantId()
	if d.discardErr != nil {
		return nil, d.discardErr
	}
	return &agentv1.DiscardStagingResponse{Success: true}, nil
}

func nodeJob(phase string) *models.CpanelMigration {
	nodeID := uuid.New()
	return &models.CpanelMigration{
		ID:         uuid.New(),
		SourceKind: models.CpanelMigrationSourceRemote,
		NodeID:     &nodeID,
		StagingID:  "slot-1",
		Status:     models.CpanelMigrationStatusRunning,
		Phase:      phase,
	}
}

func agentFor(client agentv1.MigrationServiceClient) AgentFactory {
	return func(context.Context, uuid.UUID) (agentv1.MigrationServiceClient, func() error, error) {
		return client, func() error { return nil }, nil
	}
}

// TestAVanishedStagingSlotSendsTheJobBackToStaging keeps an agent restart from
// failing an import. The node drops every slot when it restarts, which is
// deliberate, and the recovery is to fetch the archive again.
func TestAVanishedStagingSlotSendsTheJobBackToStaging(t *testing.T) {
	store := &fakeStore{stagingID: "slot-1"}
	agent := &discardingAgent{err: status.Error(codes.NotFound, "no such staging slot")}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
	job := nodeJob(models.CpanelMigrationPhaseParsing)

	err := svc.RunPhase(context.Background(), job)
	require.Error(t, err)
	require.Empty(t, store.failed, "a dropped slot is recoverable, not a failed import")
	require.Equal(t, models.CpanelMigrationPhaseStaging, store.phase)
	require.Empty(t, store.stagingID, "the stale slot id must not survive the rewind")
}

// TestAnUnreachableNodeDoesNotFailTheJob leaves the job where it is so the
// next tick retries. Failing it would throw away a staged archive because a
// node was restarting.
func TestAnUnreachableNodeDoesNotFailTheJob(t *testing.T) {
	store := &fakeStore{}
	agent := &discardingAgent{err: status.Error(codes.Unavailable, "connection refused")}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
	job := nodeJob(models.CpanelMigrationPhaseParsing)

	require.Error(t, svc.RunPhase(context.Background(), job))
	require.Empty(t, store.failed)
	require.Zero(t, store.phaseCalls)
}

// TestACancelledRunIsNotAFailedJob keeps a panel shutdown from marking every
// in-flight import failed.
func TestACancelledRunIsNotAFailedJob(t *testing.T) {
	store := &fakeStore{}
	agent := &discardingAgent{err: context.Canceled}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
	job := nodeJob(models.CpanelMigrationPhaseParsing)

	require.Error(t, svc.RunPhase(context.Background(), job))
	require.Empty(t, store.failed)
	require.Zero(t, store.phaseCalls)
}

// TestARefusedNodeFailsTheJob is the other half: an error with no recovery
// left has to stop the import rather than spin forever.
func TestARefusedNodeFailsTheJob(t *testing.T) {
	store := &fakeStore{}
	agent := &discardingAgent{err: status.Error(codes.PermissionDenied, "slot belongs to another tenant")}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
	job := nodeJob(models.CpanelMigrationPhaseParsing)

	require.Error(t, svc.RunPhase(context.Background(), job))
	require.Contains(t, store.failed, "slot belongs to another tenant")
}

// TestAFailedJobReleasesItsSlot returns the node's disk once a job can no
// longer use its archive. A failed job is never run again, and a failed
// release must not change why the job failed. The slot id is forgotten only
// when retrying cannot change the answer; a busy slot is kept for the runner
// to retry.
func TestAFailedJobReleasesItsSlot(t *testing.T) {
	for _, tc := range []struct {
		discardErr error
		forgotten  string
	}{
		{nil, "slot-1"},
		{status.Error(codes.NotFound, "gone"), "slot-1"},
		{status.Error(codes.Unimplemented, "not implemented"), ""},
		{status.Error(codes.PermissionDenied, "wrong tenant"), ""},
		{status.Error(codes.InvalidArgument, "invalid request"), ""},
		{status.Error(codes.FailedPrecondition, "in use by another call"), ""},
		{status.Error(codes.Unavailable, "connection refused"), ""},
	} {
		store := &fakeStore{}
		agent := &discardingAgent{
			err:        status.Error(codes.PermissionDenied, "slot belongs to another tenant"),
			discardErr: tc.discardErr,
		}
		svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
		job := nodeJob(models.CpanelMigrationPhaseParsing)

		err := svc.RunPhase(context.Background(), job)
		require.Error(t, err)
		require.Equal(t, codes.PermissionDenied, status.Code(err))
		require.Contains(t, store.failed, "slot belongs to another tenant")
		require.Equal(t, "slot-1", agent.discarded)
		require.Equal(t, TenantIDForJob(job.ID).String(), agent.discardTenant,
			"the node checks the slot's tenant, so the release must name it")
		require.Equal(t, tc.forgotten, store.forgotten)
	}
}

// TestAFinishedJobRetriesItsSlot: a release refused at cancel time, because a
// call still held the slot, is retried by the runner until the node lets go.
func TestAFinishedJobRetriesItsSlot(t *testing.T) {
	store := &fakeStore{}
	agent := &discardingAgent{discardErr: status.Error(codes.FailedPrecondition, "in use by another call")}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
	job := nodeJob(models.CpanelMigrationPhaseApplying)
	job.Status = models.CpanelMigrationStatusCanceled

	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Equal(t, "slot-1", agent.discarded)
	require.Empty(t, store.forgotten, "a held slot is still on the node")

	agent.discardErr = nil
	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Equal(t, "slot-1", store.forgotten)
	require.Zero(t, store.phaseCalls)
	require.Empty(t, store.failed)
	require.False(t, store.succeeded)
}

func TestFinishedCleanupRetainsASlotWithoutANode(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{Store: store})
	job := nodeJob(models.CpanelMigrationPhaseCompleted)
	job.Status = models.CpanelMigrationStatusFailed
	job.NodeID = nil

	require.NoError(t, svc.RunPhase(t.Context(), job))
	require.Empty(t, store.forgotten, "an unknown destination is not proof of release")
}

// TestApplyingWaitsForTheNodeToProvisionTheTenant stops the transfer racing
// the push that creates the tenant. ApplyData against a tenant the node does
// not hold is refused outright, and re-fetching the archive would not fix it.
func TestApplyingWaitsForTheNodeToProvisionTheTenant(t *testing.T) {
	store := &fakeStore{}
	jobID := uuid.New()
	accountID := TenantIDForJob(jobID)
	nodeID := uuid.New()
	ready := false
	svc := NewMigrationService(MigrationDeps{
		Store:    store,
		Keyring:  testKeyring(t),
		Importer: &Importer{},
		Tenants: func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
			return ready, nil
		},
	})
	job := &models.CpanelMigration{
		ID:        jobID,
		AccountID: &accountID,
		NodeID:    &nodeID,
		Status:    models.CpanelMigrationStatusRunning,
		Phase:     models.CpanelMigrationPhaseApplying,
	}

	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Empty(t, store.failed, "a tenant the node has not created yet is not a failed import")
	require.Zero(t, store.phaseCalls)

	ready = true
	require.NoError(t, svc.RunPhase(context.Background(), job))
	require.Equal(t, models.CpanelMigrationPhaseTransferring, store.phase)
}

// TestCompletingReleasesTheSlotAndToleratesAnOldNode finishes the job either
// way: the node reclaims a stale slot on its own sweep, so a failed discard
// must not turn a finished migration into a failed one.
func TestCompletingReleasesTheSlotAndToleratesAnOldNode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		discardErr error
	}{
		{"a node that released the slot", nil},
		{"a node too old to implement the call", status.Error(codes.Unimplemented, "not implemented")},
		{"a slot the node already swept", status.Error(codes.NotFound, "gone")},
		{"a node that refused", status.Error(codes.Internal, "boom")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeStore{}
			agent := &discardingAgent{discardErr: tc.discardErr}
			svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t), Agent: agentFor(agent)})
			job := nodeJob(models.CpanelMigrationPhaseCompleted)

			require.NoError(t, svc.RunPhase(context.Background(), job))
			require.Equal(t, "slot-1", agent.discarded)
			require.Equal(t, TenantIDForJob(job.ID).String(), agent.discardTenant,
				"the node checks the slot's tenant, so the release must name it")
			require.True(t, store.succeeded, "the import finished; the slot is the node's problem")
			require.Empty(t, store.failed)
		})
	}
}

// TestPhaseErrorsAreNotSwallowedByAnUnknownPhase keeps the dispatcher honest:
// a phase it does not know must not look like work that succeeded.
func TestPhaseErrorsAreNotSwallowedByAnUnknownPhase(t *testing.T) {
	store := &fakeStore{}
	svc := NewMigrationService(MigrationDeps{Store: store, Keyring: testKeyring(t)})
	job := &models.CpanelMigration{
		ID:     uuid.New(),
		Status: models.CpanelMigrationStatusRunning,
		Phase:  "not_a_phase",
	}

	err := svc.RunPhase(context.Background(), job)
	require.Error(t, err)
	require.Contains(t, store.failed, "not runnable")
}

// TestNotReadyErrorsWrapTheSentinel keeps the runner's "leave it alone"
// decision matchable rather than dependent on message text.
func TestNotReadyErrorsWrapTheSentinel(t *testing.T) {
	svc := NewMigrationService(MigrationDeps{Store: &fakeStore{}, Keyring: testKeyring(t)})
	job := uploadJob()
	require.ErrorIs(t, svc.runPhase(context.Background(), job), ErrPhaseNotReady)
}
