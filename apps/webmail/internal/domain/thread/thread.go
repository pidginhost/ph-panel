package thread

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail"
)

// Thread is the server-computed view of a conversation in a single
// mailbox. ID is stable across rebuilds for the same root message,
// the same synthetic missing parent, or, when the root has no
// Message-ID, for the same UID under the same UIDVALIDITY when the
// caller provides it.
//
// EmailUIDs is the flat, date-ordered list of UIDs belonging to the
// thread. UIDs are uint32 because that is the natural IMAP type and
// it matches mailclient.ThreadingHeader.UID.
type Thread struct {
	ID        string
	EmailUIDs []uint32
}

// ctxCheckInterval is the number of work steps between context checks
// inside a build.
const ctxCheckInterval = 1024

// container is the JWZ working node. The algorithm walks these once
// per BuildThreads call; they are never exposed beyond the package.
type container struct {
	header                *mail.Header
	messageID             string
	subjectKey            string
	promotedFromMessageID string
	parent                *container
	children              []*container
	threadHint            bool
	isReply               bool

	// set, rank, and top form a disjoint-set forest over the trees the
	// parent links build, so a cycle check or a root lookup stays near
	// constant time however deep a reference chain grows. top is kept
	// on a set's representative and names the tree's root.
	set  *container
	rank uint8
	top  *container

	// first is the earliest header in the subtree, as of the last
	// refreshFirst over it.
	first *mail.Header
}

func (b *builder) newContainer(h *mail.Header, messageID string) *container {
	c := &container{header: h, messageID: messageID}
	c.set = c
	c.top = c
	if h != nil {
		c.subjectKey, c.isReply = normalizeSubject(h.Subject, b.step)
	}
	return c
}

// builder carries the per-build context. Header scans, graph walks,
// and sorts call step to check cancellation every ctxCheckInterval steps.
type builder struct {
	ctx   context.Context
	steps uint
	err   error
}

func (b *builder) check() bool {
	if b.err == nil {
		b.err = b.ctx.Err()
	}
	return b.err == nil
}

func (b *builder) step() bool {
	b.steps++
	if b.steps%ctxCheckInterval == 0 {
		return b.check()
	}
	return b.err == nil
}

// BuildThreads runs the JWZ threading algorithm over headers from a
// single mailbox and returns one Thread per root conversation. It is
// a pure function: identical input yields identical output, with no
// I/O and no global state.
//
// The mailboxID argument is mixed into the thread ID hash so two
// mailboxes that happen to share a Message-ID still produce
// different thread IDs. Cross-folder threading is intentionally not
// performed in Phase 1.
func BuildThreads(mailboxID string, headers []mail.Header) []Thread {
	threads, _ := BuildThreadsContext(context.Background(), mailboxID, 0, headers)
	return threads
}

// BuildThreadsWithUIDValidity includes UIDVALIDITY in fallback thread
// IDs for roots that do not have a Message-ID. Callers that know the
// selected mailbox state should use this helper so UID reuse after
// mailbox recreation cannot address the wrong conversation.
func BuildThreadsWithUIDValidity(mailboxID string, uidValidity uint32, headers []mail.Header) []Thread {
	threads, _ := BuildThreadsContext(context.Background(), mailboxID, uidValidity, headers)
	return threads
}

// BuildThreadsContext is the context-aware form used by request
// paths. It performs no I/O, and its cost is bounded by the number of
// messages: each message contributes at most mail.MaxReferences
// references, independently of other messages, and every step after
// that is linear or n log n.
// The context is checked inside the long loops, so a cancelled request
// abandons even a single large conversation promptly.
func BuildThreadsContext(ctx context.Context, mailboxID string, uidValidity uint32, headers []mail.Header) ([]Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(headers) == 0 {
		return nil, nil
	}
	b := &builder{ctx: ctx}

	byID := map[string]*container{}
	nodes := make([]*container, len(headers))
	all := make([]*container, 0, len(headers))
	for i := range headers {
		if !b.check() {
			return nil, b.err
		}
		h := &headers[i]
		c := b.newContainer(h, h.MessageID)
		nodes[i] = c
		all = append(all, c)
		if h.MessageID == "" {
			continue
		}
		if _, ok := byID[h.MessageID]; !ok {
			byID[h.MessageID] = c
		}
	}

	ensure := func(id string) *container {
		if id == "" {
			return nil
		}
		if c, ok := byID[id]; ok {
			return c
		}
		c := b.newContainer(nil, id)
		byID[id] = c
		all = append(all, c)
		return c
	}

	for i := range headers {
		if !b.check() {
			return nil, b.err
		}
		h := &headers[i]
		child := nodes[i]
		if refs := boundReferences(h.References); len(refs) > 0 {
			var prev *container
			linkedReferences := false
			for _, ref := range refs {
				if !b.step() {
					return nil, b.err
				}
				if ref == "" || ref == h.MessageID {
					continue
				}
				child.threadHint = true
				cur := ensure(ref)
				if prev != nil {
					if link(prev, cur) {
						linkedReferences = true
					}
				}
				prev = cur
			}
			if link(prev, child) {
				linkedReferences = true
			}
			if linkedReferences {
				continue
			}
		}
		if parentID := b.inReplyToParentID(h.InReplyTo, h.MessageID); parentID != "" {
			child.threadHint = true
			link(ensure(parentID), child)
		}
	}

	top := make([]*container, 0)
	for _, c := range all {
		if !b.step() {
			return nil, b.err
		}
		if c.parent == nil {
			top = append(top, c)
		}
	}

	roots := make([]*container, 0, len(top))
	for _, c := range top {
		if !b.check() {
			return nil, b.err
		}
		roots = b.appendPromotedRoots(roots, c)
	}
	b.sortContainers(roots)
	roots = b.mergeDuplicateMessageIDs(roots)

	final := b.groupBySubject(roots)
	b.sortContainers(final)
	if b.err != nil {
		return nil, b.err
	}

	threads := make([]Thread, 0, len(final))
	for _, root := range final {
		if !b.check() {
			return nil, b.err
		}
		headers := b.collectHeaders(root)
		sortWithContext(b, headers, headerLess)
		uids := make([]uint32, 0, len(headers))
		for _, header := range headers {
			if !b.step() {
				return nil, b.err
			}
			uids = append(uids, header.UID)
		}
		var first *mail.Header
		if len(headers) > 0 {
			first = headers[0]
		}
		threads = append(threads, Thread{
			ID:        threadID(mailboxID, uidValidity, root, first),
			EmailUIDs: uids,
		})
	}
	if !b.check() {
		return nil, b.err
	}
	return threads, nil
}

// boundReferences keeps the last mail.MaxReferences entries of refs,
// the ones naming the closest ancestors. The cap must be per message:
// a shared budget lets unrelated mail change thread IDs and membership.
func boundReferences(refs []string) []string {
	if len(refs) > mail.MaxReferences {
		refs = refs[len(refs)-mail.MaxReferences:]
	}
	return refs
}

// inReplyToParentID returns the last ID in inReplyTo other than selfID.
// It scans from the end so a long header costs no allocation.
func (b *builder) inReplyToParentID(inReplyTo, selfID string) string {
	s := inReplyTo
	for b.step() {
		s = strings.TrimRightFunc(s, unicode.IsSpace)
		if s == "" {
			return ""
		}
		start := 0
		if space := strings.LastIndexFunc(s, unicode.IsSpace); space >= 0 {
			_, size := utf8.DecodeRuneInString(s[space:])
			start = space + size
		}
		if id := s[start:]; id != selfID {
			return id
		}
		s = s[:start]
	}
	return ""
}

func (b *builder) mergeDuplicateMessageIDs(roots []*container) []*container {
	byMessageID := make(map[string][]*container)
	for _, root := range roots {
		b.walk(root, func(c *container) {
			if c.header == nil || c.header.MessageID == "" {
				return
			}
			byMessageID[c.header.MessageID] = append(byMessageID[c.header.MessageID], c)
		})
	}

	keys := make([]string, 0, len(byMessageID))
	for messageID, duplicates := range byMessageID {
		if !b.step() {
			return roots
		}
		if len(duplicates) > 1 {
			keys = append(keys, messageID)
		}
	}
	if len(keys) == 0 {
		return roots
	}
	sortWithContext(b, keys, stringLess)
	// Duplicates are ordered by the earliest message in their subtree as
	// linked before this pass. Merges attach whole trees under canonical
	// copies, and re-reading the grown subtrees for every later group
	// would cost the tree size once per group.
	b.refreshFirst(roots)
	for _, messageID := range keys {
		if !b.step() {
			return roots
		}
		duplicates := byMessageID[messageID]
		b.sortByFirst(duplicates)
		canonical := b.duplicateCanonical(duplicates)
		for _, duplicate := range duplicates {
			if !b.step() {
				return roots
			}
			if duplicate == canonical {
				continue
			}
			mergeDuplicateContainer(canonical, duplicate)
		}
	}

	out := make([]*container, 0, len(roots))
	for _, root := range roots {
		if !b.step() {
			return out
		}
		if root.parent == nil {
			out = append(out, root)
		}
	}
	return out
}

func (b *builder) duplicateCanonical(duplicates []*container) *container {
	for _, duplicate := range duplicates {
		if !b.step() {
			return nil
		}
		if duplicate.parent != nil {
			return duplicate
		}
	}
	return duplicates[0]
}

func mergeDuplicateContainer(canonical, duplicate *container) {
	canonicalRoot := topRoot(canonical)
	duplicateRoot := topRoot(duplicate)
	if canonicalRoot == duplicateRoot {
		return
	}
	if duplicate.parent == nil {
		link(canonical, duplicate)
		return
	}
	link(canonical, duplicateRoot)
}

// walk visits root's subtree in pre-order, children in order.
func (b *builder) walk(root *container, visit func(*container)) {
	stack := []*container{root}
	for len(stack) > 0 {
		if !b.step() {
			return
		}
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		visit(c)
		for i := len(c.children) - 1; i >= 0; i-- {
			if !b.step() {
				return
			}
			stack = append(stack, c.children[i])
		}
	}
}

// link attaches child under parent. child must be a root, and the link
// is refused when parent already sits in child's tree: child has no
// parent, so it is that tree's root, and the link would close a loop
// exactly when both are in the same set.
func link(parent, child *container) bool {
	if parent == nil || child == nil || parent == child || child.parent != nil {
		return false
	}
	pr, cr := find(parent), find(child)
	if pr == cr {
		return false
	}
	child.parent = parent
	parent.children = append(parent.children, child)
	root := pr.top
	if pr.rank < cr.rank {
		pr, cr = cr, pr
	}
	cr.set = pr
	if pr.rank == cr.rank {
		pr.rank++
	}
	pr.top = root
	return true
}

// find returns c's set representative, halving the path as it goes.
func find(c *container) *container {
	for c.set != c {
		c.set = c.set.set
		c = c.set
	}
	return c
}

func topRoot(c *container) *container {
	return find(c).top
}

// detach makes c the root of its tree once its placeholder parent is
// dropped. The placeholder stays in the set but is never linked again.
func detach(c *container) {
	c.parent = nil
	find(c).top = c
}

// appendPromotedRoots drops placeholder roots that hold a single child,
// promoting the child and remembering the topmost missing Message-ID
// for a stable thread ID.
func (b *builder) appendPromotedRoots(out []*container, c *container) []*container {
	for b.step() {
		if c.header != nil {
			detach(c)
			return append(out, c)
		}
		switch len(c.children) {
		case 0:
			return out
		case 1:
			child := c.children[0]
			if child.promotedFromMessageID == "" {
				child.promotedFromMessageID = c.promotedFromMessageID
				if child.promotedFromMessageID == "" {
					child.promotedFromMessageID = c.messageID
				}
			}
			detach(child)
			c = child
		default:
			detach(c)
			return append(out, c)
		}
	}
	return out
}

func (b *builder) groupBySubject(roots []*container) []*container {
	type subjectGroup struct {
		anchors     []*container
		orphans     []*container
		hasNonReply bool
	}

	groups := make(map[string]*subjectGroup)
	final := make([]*container, 0, len(roots))
	for _, root := range roots {
		if !b.step() {
			return final
		}
		key := b.subjectGroupKey(root)
		if key == "" {
			final = append(final, root)
			continue
		}
		group := groups[key]
		if group == nil {
			group = &subjectGroup{}
			groups[key] = group
		}
		if b.hasNonReplySubject(root, key) {
			group.hasNonReply = true
		}
		if root.header == nil || root.threadHint || root.isReply {
			group.orphans = append(group.orphans, root)
			continue
		}
		group.anchors = append(group.anchors, root)
	}

	keys := make([]string, 0, len(groups))
	for key := range groups {
		if !b.step() {
			return final
		}
		keys = append(keys, key)
	}
	sortWithContext(b, keys, stringLess)
	for _, key := range keys {
		if !b.step() {
			return final
		}
		group := groups[key]
		b.sortContainers(group.anchors)
		b.sortContainers(group.orphans)
		switch {
		case len(group.orphans) == 0:
			final = append(final, group.anchors...)
		case len(group.anchors) == 0:
			if !group.hasNonReply {
				final = append(final, group.orphans...)
				continue
			}
			head := b.firstNonReplySubjectRoot(group.orphans, key)
			for _, orphan := range group.orphans {
				if !b.step() {
					return final
				}
				if orphan == head {
					continue
				}
				link(head, orphan)
			}
			final = append(final, head)
		default:
			head := group.anchors[0]
			for _, orphan := range group.orphans {
				if !b.step() {
					return final
				}
				link(head, orphan)
			}
			final = append(final, group.anchors...)
		}
	}
	return final
}

func (b *builder) firstNonReplySubjectRoot(roots []*container, key string) *container {
	for _, root := range roots {
		if b.hasNonReplySubject(root, key) {
			return root
		}
	}
	return roots[0]
}

// hasNonReplySubject reports whether any message in c's subtree carries
// key as a subject without a reply or forward prefix.
func (b *builder) hasNonReplySubject(c *container, key string) bool {
	stack := []*container{c}
	for len(stack) > 0 {
		if !b.step() {
			return false
		}
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.header != nil && !n.isReply && n.subjectKey == key {
			return true
		}
		for _, child := range n.children {
			if !b.step() {
				return false
			}
			stack = append(stack, child)
		}
	}
	return false
}

func (b *builder) subjectGroupKey(root *container) string {
	if root.header != nil {
		return root.subjectKey
	}
	return b.retainedDummySubjectKey(root)
}

func (b *builder) retainedDummySubjectKey(root *container) string {
	counts := map[string]int{}
	firstSeen := map[string]int{}
	for i, child := range root.children {
		if !b.step() {
			return ""
		}
		key := b.firstSubjectKey(child)
		if key == "" {
			continue
		}
		counts[key]++
		if _, ok := firstSeen[key]; !ok {
			firstSeen[key] = i
		}
	}

	var best string
	bestCount := 0
	bestIndex := 0
	for key, count := range counts {
		if !b.step() {
			return ""
		}
		idx := firstSeen[key]
		if best == "" || count > bestCount || count == bestCount && idx < bestIndex {
			best = key
			bestCount = count
			bestIndex = idx
		}
	}
	return best
}

// firstSubjectKey returns the subject key of the first message reached
// in pre-order from c, descending only through placeholders. A message
// with an empty key ends its own branch; the search moves to the next
// sibling.
func (b *builder) firstSubjectKey(c *container) string {
	if c.header != nil {
		return c.subjectKey
	}
	stack := []*container{c}
	for len(stack) > 0 {
		if !b.step() {
			return ""
		}
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.header != nil {
			if n.subjectKey != "" {
				return n.subjectKey
			}
			continue
		}
		for i := len(n.children) - 1; i >= 0; i-- {
			if !b.step() {
				return ""
			}
			stack = append(stack, n.children[i])
		}
	}
	return ""
}

// sortContainers orders roots by the earliest message in each subtree.
func (b *builder) sortContainers(containers []*container) {
	b.refreshFirst(containers)
	b.sortByFirst(containers)
}

// refreshFirst recomputes first for every container in the subtrees of
// cs in one post-order pass per subtree, so sorting costs the subtree
// sizes once rather than once per comparison.
func (b *builder) refreshFirst(cs []*container) {
	var order, stack []*container
	for _, root := range cs {
		order = order[:0]
		stack = append(stack[:0], root)
		for len(stack) > 0 {
			if !b.step() {
				return
			}
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			order = append(order, c)
			for _, child := range c.children {
				if !b.step() {
					return
				}
				stack = append(stack, child)
			}
		}
		// Pre-order reversed visits every child before its parent.
		for i := len(order) - 1; i >= 0; i-- {
			if !b.step() {
				return
			}
			c := order[i]
			first := c.header
			for _, child := range c.children {
				if !b.step() {
					return
				}
				if child.first != nil && (first == nil || headerLess(child.first, first)) {
					first = child.first
				}
			}
			c.first = first
		}
	}
}

func (b *builder) sortByFirst(containers []*container) {
	sortWithContext(b, containers, func(a, c *container) bool {
		return firstLess(a.first, c.first)
	})
}

// firstLess orders subtree-earliest headers; a subtree without any
// message sorts first.
func firstLess(a, b *mail.Header) bool {
	if a == nil || b == nil {
		return b != nil
	}
	return headerLess(a, b)
}

// collectHeaders returns every message header in root's subtree.
func (b *builder) collectHeaders(root *container) []*mail.Header {
	var out []*mail.Header
	b.walk(root, func(c *container) {
		if c.header != nil {
			out = append(out, c.header)
		}
	})
	return out
}

func headerLess(a, b *mail.Header) bool {
	if !sameTime(a.Date, b.Date) {
		return a.Date.Before(b.Date)
	}
	if a.UID != b.UID {
		return a.UID < b.UID
	}
	return a.MessageID < b.MessageID
}

func sameTime(a, b time.Time) bool {
	return a.Equal(b)
}

// threadID names a thread after its root Message-ID (or the topmost
// missing ancestor it was promoted from). A root without either falls
// back to the UID of the earliest message, qualified by UIDVALIDITY
// when the caller supplies it.
func threadID(mailboxID string, uidValidity uint32, root *container, first *mail.Header) string {
	messageID := root.messageID
	if root.promotedFromMessageID != "" {
		messageID = root.promotedFromMessageID
	}
	if messageID != "" {
		sum := sha256.Sum256([]byte(mailboxID + "\x00" + messageID))
		return "t-" + hex.EncodeToString(sum[:8])
	}
	header := root.header
	if header == nil {
		header = first
	}
	src := mailboxID + "\x00"
	if header != nil {
		if uidValidity != 0 {
			src += "uidvalidity:" + uint32ToStr(uidValidity) + "|"
		}
		src += "uid:" + uint32ToStr(header.UID)
	}
	sum := sha256.Sum256([]byte(src))
	return "t-" + hex.EncodeToString(sum[:8])
}

// uint32ToStr formats a uint32 as decimal without pulling in strconv
// for one call.
func uint32ToStr(u uint32) string {
	const digits = "0123456789"
	if u == 0 {
		return "0"
	}
	buf := [10]byte{}
	pos := len(buf)
	for u > 0 {
		pos--
		buf[pos] = digits[u%10]
		u /= 10
	}
	return string(buf[pos:])
}
