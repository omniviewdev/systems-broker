// Package identity exposes read-only local account and broker credential snapshots.
package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxRecords        = 65536
	maxMembers        = 4096
	maxMemberships    = 262144
	maxDirectoryBytes = 16 << 20
	maxLineBytes      = 64 << 10
	collectionTimeout = 3 * time.Second
	cacheTTL          = 15 * time.Second
	usersProbeID      = "identity.users"
	groupsProbeID     = "identity.groups"
	currentProbeID    = "identity.current"
)

type account struct{ id, gid, name, display, home, uuid string }
type localGroup struct {
	id, name string
	members  []string
}
type directory struct {
	users             []account
	groups            []localGroup
	userErr, groupErr error
	observed          time.Time
	source            string
	partial           bool
	limitations       []string
}
type credentials struct {
	uid, gid, euid, egid    string
	groups, effectiveGroups []string
	source                  string
	limitations             []string
	partial                 bool
}

type directoryCache struct {
	gate    chan struct{}
	value   *directory
	expires time.Time
	load    func(context.Context) (*directory, error)
}

func newCache(load func(context.Context) (*directory, error)) *directoryCache {
	return &directoryCache{gate: make(chan struct{}, 1), load: load}
}

// get never starts a background lookup. A cancelled caller cannot leave an NSS
// lookup or a waiter goroutine behind. All cache access uses this bounded gate.
func (c *directoryCache) get(ctx context.Context) (*directory, error) {
	if err := ctx.Err(); err != nil {
		return nil, status(err, "local directory")
	}
	select {
	case c.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, status(ctx.Err(), "local directory")
	}
	defer func() { <-c.gate }()
	if err := ctx.Err(); err != nil {
		return nil, status(err, "local directory")
	}
	if c.value != nil && time.Now().Before(c.expires) {
		return c.value, nil
	}
	d, err := c.load(ctx)
	if err != nil {
		return nil, status(err, "local directory")
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, status(contextErr, "local directory")
	}
	c.value, c.expires = d, time.Now().Add(cacheTTL)
	return d, nil
}

func (c *directoryCache) peek() *directory {
	select {
	case c.gate <- struct{}{}:
		defer func() { <-c.gate }()
		if c.value != nil && time.Now().Before(c.expires) {
			return c.value
		}
	default:
	}
	return nil
}

type probe struct {
	id    string
	cache *directoryCache
}

// New returns local users, local groups, and real/effective broker identity
// probes. The probes share a short-lived immutable local-directory cache.
func New() []extension.Probe {
	cache := newCache(loadDirectory)
	return []extension.Probe{
		&probe{id: usersProbeID, cache: cache},
		&probe{id: groupsProbeID, cache: cache},
		&probe{id: currentProbeID, cache: cache},
	}
}

func (p *probe) Descriptor() *v1.Descriptor {
	description := "Local user accounts; not an enterprise directory enumeration"
	if p.id == groupsProbeID {
		description = "Local groups and direct local membership; not an enterprise directory enumeration"
	}
	if p.id == currentProbeID {
		description = "Broker real and effective credentials with native supplementary group IDs"
	}
	return &v1.Descriptor{
		Id: p.id, Version: "1", Description: description, Domain: "identity",
		Platforms:  []string{"linux", "darwin", "windows"},
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:       "snapshot", Facilities: []string{identityFacility()}, Privileges: []string{"current user"},
		Cost: "bounded native reads; local directory cached for 15 seconds", Sensitivity: "account and group metadata",
		DefaultEnabled: true, Fallback: "No NSS, LDAP, Active Directory, or shell fallback",
	}
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	batch, err := p.Collect(ctx, nil)
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Source:      identityFacility(),
		Status:      v1.CapabilityStatus_AVAILABLE,
	}
	if err != nil {
		capability.Status, capability.Reason = capabilityError(err)
		return capability
	}
	capability.Source = batch.GetMetadata().GetSource()
	if batch.GetMetadata().GetPartial() {
		capability.Status = v1.CapabilityStatus_DEGRADED
	}
	capability.Reason = strings.Join(batch.GetMetadata().GetLimitations(), "; ")
	return capability
}

func (p *probe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	ctx, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return nil, status(err, p.id)
	}
	if p.id == currentProbeID {
		return p.collectCurrent(ctx, start)
	}
	d, err := p.cache.get(ctx)
	if err != nil {
		return nil, err
	}
	if p.id == usersProbeID && d.userErr != nil {
		return nil, status(d.userErr, "local users")
	}
	if p.id == groupsProbeID && d.groupErr != nil {
		return nil, status(d.groupErr, "local groups")
	}
	batch := newBatch(start, d.observed, d.source, d.partial, d.limitations)
	batch.Metadata.Limitations = append(
		batch.GetMetadata().GetLimitations(),
		"Only the local account store is enumerated; NSS, LDAP and Active Directory are not queried",
	)
	if p.id == usersProbeID {
		err = p.collectUsers(ctx, d, batch)
	} else {
		err = p.collectGroups(ctx, d, batch)
	}
	if err != nil {
		return nil, err
	}
	batch.CollectionEndUnixNano = time.Now().UnixNano()
	return batch, nil
}

func (p *probe) collectUsers(ctx context.Context, d *directory, batch *v1.Batch) error {
	if d.groupErr != nil {
		markPartial(batch, "Local groups unavailable; supplementary local membership is incomplete")
	}
	memberships := userMemberships(d)
	batch.Records = make([]*v1.Record, 0, len(d.users))
	for _, u := range d.users {
		if err := ctx.Err(); err != nil {
			return status(err, p.id)
		}
		members := memberships[u.id]
		if len(members) > maxMembers {
			members = members[:maxMembers]
			markPartial(batch, "Per-user membership limit reached")
		}
		batch.Records = append(batch.GetRecords(), identityRecord(u.id, &v1.Identity{
			UserId: u.id, GroupId: u.gid, Name: u.name, DisplayName: u.display,
			Home: u.home, MemberIds: members, Source: d.source,
		}))
	}
	return nil
}

func groupIndexes(users []account) (map[string]string, map[string][]string) {
	byName := make(map[string]string, len(users))
	primary := make(map[string][]string)
	for _, u := range users {
		byName[u.name] = u.id
		byName["sid:"+u.id] = u.id
		if u.uuid != "" {
			byName["uuid:"+u.uuid] = u.id
		}
		if u.gid != "" {
			primary[u.gid] = append(primary[u.gid], u.id)
		}
	}
	return byName, primary
}

func resolveMember(name string, byName map[string]string, batch *v1.Batch) string {
	id, ok := byName[name]
	switch {
	case ok:
		return id
	case strings.HasPrefix(name, "sid:"):
		return strings.TrimPrefix(name, "sid:")
	case strings.HasPrefix(name, "uuid:"), strings.HasPrefix(name, "group-uuid:"):
		markPartial(batch, "Some membership references are unresolved UUIDs or nested groups")
		return name
	default:
		markPartial(batch, "Some group members have no local numeric ID; name: IDs preserve unresolved names")
		return "name:" + name
	}
}

func groupMemberships(
	g *localGroup,
	primary []string,
	byName map[string]string,
	budget *int,
	batch *v1.Batch,
) []string {
	capacity := min(maxMembers, len(g.members)+len(primary), *budget)
	members := make([]string, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	add := func(id string) {
		if _, ok := seen[id]; ok {
			return
		}
		if len(members) >= maxMembers || *budget == 0 {
			markPartial(batch, "Group membership limit reached")
			return
		}
		seen[id] = struct{}{}
		members = append(members, id)
		*budget--
	}
	for _, name := range g.members {
		add(resolveMember(name, byName, batch))
	}
	for _, id := range primary {
		add(id)
	}
	sort.Strings(members)
	return members
}

func (p *probe) collectGroups(ctx context.Context, d *directory, batch *v1.Batch) error {
	byName, primary := groupIndexes(d.users)
	batch.Records = make([]*v1.Record, 0, len(d.groups))
	budget := maxMemberships
	for index := range d.groups {
		if err := ctx.Err(); err != nil {
			return status(err, p.id)
		}
		g := &d.groups[index]
		members := groupMemberships(g, primary[g.id], byName, &budget, batch)
		batch.Records = append(batch.GetRecords(), identityRecord(g.id, &v1.Identity{
			GroupId: g.id, Name: g.name, Group: true, MemberIds: members, Source: d.source,
		}))
	}
	if d.userErr != nil {
		markPartial(batch, "Local users unavailable; primary group membership cannot be joined")
	}
	return nil
}

func (p *probe) collectCurrent(ctx context.Context, start time.Time) (*v1.Batch, error) {
	creds, err := currentCredentials(ctx)
	if err != nil {
		return nil, status(err, "current credentials")
	}
	batch := newBatch(start, time.Now(), creds.source, creds.partial, creds.limitations)
	// Names are optional and come only from an already-cached local scan.
	// Current credentials never start an account enumeration or NSS lookup.
	d := p.cache.peek()
	batch.Metadata.Limitations = append(
		batch.GetMetadata().GetLimitations(),
		"Names are optional cached local-account enrichment; numeric IDs are authoritative",
	)
	makeCurrent := func(uid, gid string, groups []string) *v1.Identity {
		identity := &v1.Identity{
			UserId:          uid,
			GroupId:         gid,
			EffectiveUserId: creds.euid,
			Current:         true,
			MemberIds:       append([]string(nil), groups...),
			Source:          creds.source,
		}
		if d != nil {
			for _, u := range d.users {
				if u.id == uid {
					identity.Name, identity.DisplayName, identity.Home = u.name, u.display, u.home
					break
				}
			}
		}
		return identity
	}
	batch.Records = []*v1.Record{
		identityRecord("current", makeCurrent(creds.uid, creds.gid, creds.groups)),
		identityRecord("effective", makeCurrent(creds.euid, creds.egid, creds.effectiveGroups)),
	}
	batch.CollectionEndUnixNano = time.Now().UnixNano()
	return batch, nil
}

func userMemberships(d *directory) map[string][]string {
	byName := make(map[string]string, len(d.users))
	memberships := make(map[string][]string, len(d.users))
	for _, u := range d.users {
		byName[u.name] = u.id
		byName["sid:"+u.id] = u.id
		if u.uuid != "" {
			byName["uuid:"+u.uuid] = u.id
		}
		if u.gid != "" {
			memberships[u.id] = []string{u.gid}
		}
	}
	for _, g := range d.groups {
		for _, name := range g.members {
			if id, ok := byName[name]; ok {
				memberships[id] = append(memberships[id], g.id)
			}
		}
	}
	for id, groups := range memberships {
		sort.Strings(groups)
		memberships[id] = unique(groups)
	}
	return memberships
}

func unique(values []string) []string {
	if len(values) == 0 {
		return values
	}
	n := 1
	for _, value := range values[1:] {
		if value != values[n-1] {
			values[n] = value
			n++
		}
	}
	return values[:n]
}

func identityRecord(id string, identity *v1.Identity) *v1.Record {
	return &v1.Record{Id: id, Value: &v1.Record_Identity{Identity: identity}}
}
func newBatch(start, observed time.Time, source string, partial bool, limitations []string) *v1.Batch {
	state := v1.SyncState_SYNCHRONIZED
	if partial {
		state = v1.SyncState_PARTIAL
	}
	return &v1.Batch{
		Metadata: &v1.Metadata{
			ObservedUnixNano: observed.UnixNano(),
			Source:           source,
			Partial:          partial,
			Limitations:      append([]string(nil), limitations...),
		},
		Kind:                    v1.EventKind_SNAPSHOT,
		SyncState:               state,
		CollectionStartUnixNano: start.UnixNano(),
		SourceType:              "snapshot",
	}
}
func markPartial(batch *v1.Batch, limitation string) {
	batch.Metadata.Partial = true
	batch.SyncState = v1.SyncState_PARTIAL
	if slices.Contains(batch.GetMetadata().GetLimitations(), limitation) {
		return
	}
	batch.Metadata.Limitations = append(batch.GetMetadata().GetLimitations(), limitation)
}
func status(err error, operation string) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, context.Canceled):
		code = v1.Code_CANCELLED
	case errors.Is(err, context.DeadlineExceeded):
		code = v1.Code_DEADLINE_EXCEEDED
	case errors.Is(err, os.ErrPermission):
		code = v1.Code_PERMISSION_DENIED
	case errors.Is(err, os.ErrNotExist):
		code = v1.Code_NOT_FOUND
	}
	return extension.Status(code, "%s: %v", operation, err)
}
func capabilityError(err error) (v1.CapabilityStatus, string) {
	if native, ok := errors.AsType[*extension.Error](err); ok {
		switch native.Code {
		case v1.Code_UNSUPPORTED:
			return v1.CapabilityStatus_UNSUPPORTED_OS, native.Message
		case v1.Code_PERMISSION_DENIED:
			return v1.CapabilityStatus_CAP_PERMISSION_DENIED, native.Message
		case v1.Code_RESOURCE_EXHAUSTED:
			return v1.CapabilityStatus_RESOURCE_LIMIT, native.Message
		case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED,
			v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
			v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
			v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED,
			v1.Code_INCOMPATIBLE_VERSION:
			return v1.CapabilityStatus_FAILED, fmt.Sprint(err)
		}
	}
	return v1.CapabilityStatus_FAILED, fmt.Sprint(err)
}
