package thread

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
)

func TestInReplyToParentIDUnicodeSeparators(t *testing.T) {
	for _, space := range []string{" ", "\t", "\u00a0", "\u2003", "\u3000"} {
		t.Run(fmt.Sprintf("%U", []rune(space)[0]), func(t *testing.T) {
			b := &builder{ctx: context.Background()}
			require.Equal(t, "parent@x", b.inReplyToParentID("older@x"+space+"parent@x", "self@x"))
			require.Equal(t, "parent@x", b.inReplyToParentID("parent@x"+space+"self@x"+space, "self@x"))
			require.Empty(t, b.inReplyToParentID(space+"self@x"+space+"self@x", "self@x"))
		})
	}
}

func TestBuildThreadsUnrelatedMailPreservesThreadID(t *testing.T) {
	header := mail.Header{UID: 1, MessageID: "reply@x", References: uniqueRefs("missing", 30)}
	before := BuildThreads("mbox", []mail.Header{header})
	after := BuildThreads("mbox", []mail.Header{header, {UID: 2, MessageID: "unrelated@x"}})
	require.Len(t, before, 1)
	require.Len(t, after, 2)
	require.Equal(t, before[0], after[0], "unrelated mail must not rename a conversation")
}

func TestBuildThreadsUnrelatedMailPreservesAncestry(t *testing.T) {
	root := mail.Header{UID: 1, MessageID: "root@x"}
	reply := mail.Header{UID: 2, MessageID: "reply@x", References: append([]string{"root@x"}, uniqueRefs("missing", 9)...)}
	before := BuildThreads("mbox", []mail.Header{root, reply})
	heavy := mail.Header{UID: 3, MessageID: "unrelated@x", References: uniqueRefs("heavy", 64)}
	after := BuildThreads("mbox", []mail.Header{heavy, root, reply})
	require.Len(t, before, 1)
	require.Len(t, after, 2)
	require.Equal(t, before[0], after[0], "unrelated references must not split an existing conversation")
}

func TestBuildThreadsContextChecksBeforeReturning(t *testing.T) {
	// A single message has fewer than ctxCheckInterval work steps. Cancel
	// after the per-root check, so only the final check can observe it.
	ctx := &cancelAfterContext{Context: context.Background(), limit: 5}
	threads, err := BuildThreadsContext(ctx, "mbox", 1, []mail.Header{{UID: 1, MessageID: "a@x"}})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, threads)
}

func TestBuilderCancelsDuringSubjectNormalization(t *testing.T) {
	b := &builder{ctx: &cancelAfterContext{Context: context.Background()}}
	b.newContainer(&mail.Header{Subject: strings.Repeat("Re: [list] ", 10_000)}, "message@x")
	require.ErrorIs(t, b.err, context.Canceled)
	require.Equal(t, uint(ctxCheckInterval), b.steps)
}

func TestBuilderCancelsDuringInReplyToScan(t *testing.T) {
	b := &builder{ctx: &cancelAfterContext{Context: context.Background()}}
	id := b.inReplyToParentID("parent@x "+strings.Repeat("self@x ", 10_000), "self@x")
	require.ErrorIs(t, b.err, context.Canceled)
	require.Empty(t, id)
}
