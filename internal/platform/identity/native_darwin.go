//go:build darwin

package identity

import (
	"context"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const darwinIDModulus = 1 << 32

type openDirectoryRuntime struct {
	gate  chan struct{}
	mu    sync.Mutex
	next  uintptr
	query *openDirectoryQuery
}

// OpenDirectory is serialized across probe sets, not merely within one cache.
// The native callback bridge resolves integer tokens through this process owner.
//
//nolint:gochecknoglobals // One native callback registry and cancellable gate must span all probe sets.
var darwinOpenDirectory = openDirectoryRuntime{gate: make(chan struct{}, 1)}

type openDirectoryStore struct {
	api              *openDirectoryAPI
	node, attributes uintptr
	buffer           []byte
}

type openDirectoryQuery struct {
	mu                              sync.Mutex
	owner                           *openDirectoryRuntime
	store                           *openDirectoryStore
	ctx                             context.Context
	directory                       *directory
	handle, loop, token             uintptr
	groups, scheduled, closed, done bool
	err                             error
	scanned, bytesLeft, membersLeft int
	seen                            map[string]struct{}
}

func identityFacility() string {
	return "darwin:OpenDirectory-local+native-credentials"
}

func loadDirectory(ctx context.Context) (*directory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner := &darwinOpenDirectory
	select {
	case owner.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-owner.gate }()
	api, err := loadOpenDirectory()
	if err != nil {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "Native OpenDirectory framework unavailable: %v", err)
	}
	// CFRunLoop callbacks run on this collecting thread. No Go lookup worker
	// survives a timeout, and no native call retains a pointer to Go state.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	store, err := api.openStore(ctx)
	if err != nil {
		return nil, err
	}
	defer store.close()
	d := &directory{observed: time.Now(), source: "darwin:OpenDirectory:/Local/Default"}
	for _, groups := range []bool{false, true} {
		query := &openDirectoryQuery{
			owner: owner, store: store, ctx: ctx, directory: d, groups: groups,
			bytesLeft: maxDirectoryBytes, membersLeft: maxMemberships,
			seen: make(map[string]struct{}),
		}
		queryErr := query.run()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if groups {
			d.groupErr = queryErr
		} else {
			d.userErr = queryErr
		}
	}
	if d.groupErr != nil {
		d.partial = true
		d.limitations = appendUnique(
			d.limitations,
			"Local OpenDirectory groups unavailable; local user membership is incomplete",
		)
	}
	return d, nil
}

func (api *openDirectoryAPI) openStore(ctx context.Context) (*openDirectoryStore, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name := api.stringCreate(0, "/Local/Default", cfUTF8Encoding)
	if name == 0 {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "OpenDirectory node-name allocation failed")
	}
	defer api.release(name)
	var nativeError uintptr
	node := api.nodeCreate(0, api.session, name, &nativeError)
	if nativeError != 0 {
		defer api.release(nativeError)
	}
	if node == 0 {
		return nil, api.nativeError(nativeError, "Open local OpenDirectory node")
	}
	attributes := api.arrayCreate(0, &api.attributes[0], int64(len(api.attributes)), api.arrayCallbacks)
	if attributes == 0 {
		api.release(node)
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "OpenDirectory attribute-array allocation failed")
	}
	return &openDirectoryStore{api: api, node: node, attributes: attributes, buffer: make([]byte, maxLineBytes+1)}, nil
}

func (store *openDirectoryStore) close() {
	store.api.release(store.attributes)
	store.api.release(store.node)
}

func (query *openDirectoryQuery) activate() error {
	owner := query.owner
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.query != nil || owner.next == ^uintptr(0) {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "OpenDirectory native query slot is unavailable")
	}
	owner.next++
	query.token = owner.next
	owner.query = query
	return nil
}

func (query *openDirectoryQuery) retire() {
	owner := query.owner
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if owner.query == query {
		owner.query = nil
	}
}

func (query *openDirectoryQuery) run() error {
	if err := query.ctx.Err(); err != nil {
		return err
	}
	api := query.store.api
	recordType := api.users
	if query.groups {
		recordType = api.groups
	}
	var nativeError uintptr
	query.handle = api.queryCreate(
		0,
		query.store.node,
		recordType,
		api.attributes[darwinAttributeName],
		odMatchAny,
		0,
		query.store.attributes,
		maxRecords+1,
		&nativeError,
	)
	if nativeError != 0 {
		defer api.release(nativeError)
	}
	if query.handle == 0 {
		return api.nativeError(nativeError, "Create local OpenDirectory query")
	}
	defer query.close()
	query.loop = api.runLoopCurrent()
	if query.loop == 0 {
		return extension.Status(v1.Code_INTERNAL, "OpenDirectory collecting thread has no native run loop")
	}
	if err := query.activate(); err != nil {
		return err
	}
	// The user-info value is a monotonically increasing integer, never a Go
	// pointer. Retired tokens make late native callbacks harmless.
	api.queryCallback(query.handle, api.callback, query.token)
	api.querySchedule(query.handle, query.loop, api.runLoopMode)
	query.scheduled = true
	for {
		if err := query.ctx.Err(); err != nil {
			return err
		}
		query.mu.Lock()
		done, err := query.done, query.err
		query.mu.Unlock()
		if done {
			return err
		}
		if pollErr := query.poll(); pollErr != nil {
			return pollErr
		}
	}
}

func (query *openDirectoryQuery) poll() error {
	api := query.store.api
	switch result := api.runLoopRun(api.runLoopMode, darwinRunLoopSliceSeconds, 1); result {
	case cfRunLoopTimedOut, cfRunLoopHandledSource:
		return nil
	case cfRunLoopFinished, cfRunLoopStopped:
		query.mu.Lock()
		done := query.done
		query.mu.Unlock()
		if done {
			return nil
		}
		return extension.Status(v1.Code_INTERNAL, "OpenDirectory native run loop stopped before query completion")
	default:
		return extension.Status(v1.Code_INTERNAL, "OpenDirectory native run loop returned unknown status %d", result)
	}
}

func (query *openDirectoryQuery) close() {
	query.mu.Lock()
	query.closed = true
	query.mu.Unlock()
	query.retire()
	api := query.store.api
	if query.scheduled {
		api.queryUnschedule(query.handle, query.loop, api.runLoopMode)
	}
	api.queryCallback(query.handle, 0, 0)
	api.release(query.handle)
}

func openDirectoryCallback(handle, records, nativeError, token uintptr) {
	owner := &darwinOpenDirectory
	owner.mu.Lock()
	query := owner.query
	if query == nil || query.token != token {
		owner.mu.Unlock()
		return
	}
	owner.mu.Unlock()
	query.mu.Lock()
	defer query.mu.Unlock()
	if query.closed || query.done || query.handle != handle {
		return
	}
	if nativeError != 0 {
		query.err = query.store.api.nativeError(nativeError, "Read local OpenDirectory records")
		query.done = true
		return
	}
	if records == 0 {
		query.done = true
		return
	}
	query.receive(records)
}

// receive uses borrowed callback results only while the callback is active.
// Only copied Go strings survive it; native details are released per record.
func (query *openDirectoryQuery) receive(records uintptr) {
	api := query.store.api
	if api.typeID(records) != api.arrayTypeID {
		query.err = extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a non-array query result")
		query.done = true
		return
	}
	count := api.arrayCount(records)
	if count < 0 {
		query.err = extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a negative native result count")
		query.done = true
		return
	}
	for index := range count {
		if query.ctx.Err() != nil {
			query.err, query.done = query.ctx.Err(), true
			return
		}
		if query.scanned == maxRecords {
			query.stopAtLimit("OpenDirectory native account scan limit reached")
			return
		}
		query.scanned++
		err := query.record(api.arrayValue(records, index))
		if err != nil {
			query.err, query.done = err, true
			return
		}
		if query.done {
			return
		}
	}
}

func (query *openDirectoryQuery) record(record uintptr) error {
	api := query.store.api
	if record == 0 || api.typeID(record) != api.recordTypeID {
		return extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a non-record query value")
	}
	var nativeError uintptr
	details := api.recordDetails(record, query.store.attributes, &nativeError)
	if nativeError != 0 {
		defer api.release(nativeError)
	}
	if details == 0 {
		return api.nativeError(nativeError, "Copy local OpenDirectory record attributes")
	}
	defer api.release(details)
	if api.typeID(details) != api.dictionaryTypeID {
		return extension.Status(v1.Code_INTERNAL, "OpenDirectory returned non-dictionary account attributes")
	}
	if query.groups {
		return query.group(details)
	}
	return query.user(details)
}

func (query *openDirectoryQuery) values(details uintptr, field int) (uintptr, int64, error) {
	if err := query.ctx.Err(); err != nil {
		return 0, 0, err
	}
	api := query.store.api
	values := api.dictionaryValue(details, api.attributes[field])
	if values == 0 {
		return 0, 0, nil
	}
	if api.typeID(values) != api.arrayTypeID {
		return 0, 0, extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a non-array account attribute")
	}
	count := api.arrayCount(values)
	if count < 0 {
		return 0, 0, extension.Status(v1.Code_INTERNAL, "OpenDirectory returned a negative account attribute count")
	}
	if count > maxMembers {
		count = maxMembers
		query.markPartial("OpenDirectory attribute value limit reached")
	}
	return values, count, nil
}

func (query *openDirectoryQuery) scalar(details uintptr, field int) (string, error) {
	values, count, err := query.values(details, field)
	if err != nil || count == 0 {
		return "", err
	}
	api := query.store.api
	return api.text(api.arrayValue(values, 0), query.store.buffer)
}

func (query *openDirectoryQuery) user(details uintptr) error {
	name, err := query.scalar(details, darwinAttributeName)
	if err != nil {
		return err
	}
	uidValue, err := query.scalar(details, darwinAttributeUID)
	if err != nil {
		return err
	}
	gidValue, err := query.scalar(details, darwinAttributeGID)
	if err != nil {
		return err
	}
	uid, uidValid := darwinNumericID(uidValue)
	gid, gidValid := darwinNumericID(gidValue)
	if name == "" || !uidValid || !gidValid {
		query.markPartial("Some local OpenDirectory users have missing or invalid native identity fields")
		return nil
	}
	if _, duplicate := query.seen[uid]; duplicate {
		query.markPartial("Some local OpenDirectory users have duplicate native IDs; first record retained")
		return nil
	}
	display, err := query.scalar(details, darwinAttributeDisplay)
	if err != nil {
		return err
	}
	home, err := query.scalar(details, darwinAttributeHome)
	if err != nil {
		return err
	}
	uuid, err := query.scalar(details, darwinAttributeUUID)
	if err != nil {
		return err
	}
	uuid = strings.ToUpper(uuid)
	if !query.reserveBytes(len(uid) + len(gid) + len(name) + len(display) + len(home) + len(uuid)) {
		return nil
	}
	query.seen[uid] = struct{}{}
	query.directory.users = append(
		query.directory.users,
		account{id: uid, gid: gid, name: name, display: display, home: home, uuid: uuid},
	)
	return nil
}

func (query *openDirectoryQuery) group(details uintptr) error {
	name, err := query.scalar(details, darwinAttributeName)
	if err != nil {
		return err
	}
	gidValue, err := query.scalar(details, darwinAttributeGID)
	if err != nil {
		return err
	}
	gid, valid := darwinNumericID(gidValue)
	if name == "" || !valid {
		query.markPartial("Some local OpenDirectory groups have missing or invalid native identity fields")
		return nil
	}
	if _, duplicate := query.seen[gid]; duplicate {
		query.markPartial("Some local OpenDirectory groups have duplicate native IDs; first record retained")
		return nil
	}
	if !query.reserveBytes(len(gid) + len(name)) {
		return nil
	}
	query.seen[gid] = struct{}{}
	group := localGroup{id: gid, name: name}
	for _, field := range []int{darwinAttributeGroupNames, darwinAttributeMemberUUIDs, darwinAttributeNestedUUIDs} {
		if memberErr := query.members(details, field, &group); memberErr != nil {
			return memberErr
		}
		if query.done {
			break
		}
	}
	query.directory.groups = append(query.directory.groups, group)
	return nil
}

func (query *openDirectoryQuery) members(details uintptr, field int, group *localGroup) error {
	values, count, err := query.values(details, field)
	if err != nil {
		return err
	}
	api := query.store.api
	for index := range count {
		if ctxErr := query.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if query.membersLeft == 0 || len(group.members) == maxMembers {
			query.markPartial("OpenDirectory direct membership limit reached")
			return nil
		}
		member, textErr := api.text(api.arrayValue(values, index), query.store.buffer)
		if textErr != nil {
			return textErr
		}
		if member == "" {
			continue
		}
		switch field {
		case darwinAttributeMemberUUIDs:
			member = "uuid:" + strings.ToUpper(member)
		case darwinAttributeNestedUUIDs:
			member = "group-uuid:" + strings.ToUpper(member)
			query.markPartial(
				"Nested OpenDirectory groups are preserved as group-uuid: references, not recursively expanded",
			)
		}
		if !query.reserveBytes(len(member)) {
			return nil
		}
		group.members = append(group.members, member)
		query.membersLeft--
	}
	return nil
}

func (query *openDirectoryQuery) reserveBytes(size int) bool {
	if size > query.bytesLeft {
		query.stopAtLimit("OpenDirectory retained account text limit reached")
		return false
	}
	query.bytesLeft -= size
	return true
}

func (query *openDirectoryQuery) markPartial(reason string) {
	query.directory.partial = true
	query.directory.limitations = appendUnique(query.directory.limitations, reason)
}

func (query *openDirectoryQuery) stopAtLimit(reason string) {
	query.markPartial(reason)
	query.done = true
}

func darwinNumericID(value string) (string, bool) {
	if id, ok := numericID(value); ok {
		return id, true
	}
	id, err := strconv.ParseInt(value, 10, 32)
	if err != nil || id >= 0 {
		return "", false
	}
	return strconv.FormatInt(id+darwinIDModulus, 10), true
}

func appendUnique(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}
