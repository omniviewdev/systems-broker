//go:build linux

package linuxnetwork

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeCollectionTimeout = 5 * time.Second
	ifInfoRequestSize       = 16
	ifAddrRequestSize       = 8
	routeRequestSize        = 12
	neighborRequestSize     = 12
	socketDiagRequestSize   = 56
)

type collection struct {
	metadata   *v1.Metadata
	issues     issueSet
	successful int
	firstError error
	// Field-quality caveats alone do not make unseen resource membership unknown.
	membershipIncomplete bool
}

func (s *issueSet) merge(other issueSet) {
	for _, value := range other.values {
		s.add(value)
	}
}

func (c *collection) result(label string, err error) error {
	if err != nil {
		c.membershipIncomplete = true
	}
	return c.fieldResult(label, err)
}

func (c *collection) fieldResult(label string, err error) error {
	if err == nil {
		c.successful++
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nativeError(err, label)
	}
	if c.firstError == nil {
		c.firstError = nativeError(err, label)
	}
	c.issues.add(dumpIssue(label, err))
	return nil
}

func (p *probe) collect(parent context.Context, req *v1.Request, filter *networkFilter) (*v1.Batch, error) {
	ctx, cancel := context.WithTimeout(parent, collectionTimeout(req))
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, "network collection")
	}
	// Netlink sockets belong to the calling thread's network namespace. Pin the
	// thread while reading its identity and opening sockets; never call setns.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	namespace, namespaceErr := currentNetworkNamespace()
	if namespaceErr != nil {
		return nil, namespaceErr
	}
	if filter.namespace != "" && filter.namespace != namespace {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"only current network namespace %s is visible; namespace switching is not supported",
			namespace,
		)
	}
	start := time.Now().UnixNano()
	c := newCollection(namespace, start)
	records, collectErr := p.collectRecords(ctx, c, filter)
	if collectErr != nil {
		return nil, collectErr
	}
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, "network collection")
	}
	if c.successful == 0 && c.firstError != nil {
		return nil, c.firstError
	}
	records = c.uniqueRecords(records)
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, "network collection")
	}
	return p.snapshot(c, records, start), nil
}

func collectionTimeout(req *v1.Request) time.Duration {
	timeout := nativeCollectionTimeout
	if requested := time.Duration(req.GetTimeoutMs()) * time.Millisecond; requested != 0 && requested < timeout {
		timeout = requested
	}
	return timeout
}

func currentNetworkNamespace() (string, error) {
	namespace, err := os.Readlink("/proc/thread-self/ns/net")
	if err != nil {
		namespace, err = os.Readlink("/proc/self/task/" + strconv.Itoa(unix.Gettid()) + "/ns/net")
	}
	if err != nil {
		return "", nativeError(err, "read current network namespace")
	}
	if !validNamespace(namespace, "net") {
		return "", nativeError(errMalformed, "read current network namespace")
	}
	return namespace, nil
}

func newCollection(namespace string, observed int64) *collection {
	c := &collection{metadata: &v1.Metadata{
		Namespace:        namespace,
		Source:           "linux/netlink",
		ObservedUnixNano: observed,
		HostId:           readHostID(),
		BootId:           readIdentityFile("/proc/sys/kernel/random/boot_id"),
	}}
	if c.metadata.GetHostId() == "" || c.metadata.GetBootId() == "" {
		c.issues.add("machine or boot identity is unavailable; identity metadata is partial")
	}
	return c
}

func (p *probe) collectRecords(ctx context.Context, c *collection, filter *networkFilter) ([]*v1.Record, error) {
	switch p.kind {
	case kindInterfaces:
		return collectInterfaces(ctx, c, filter)
	case kindRoutes:
		return collectRoutes(ctx, c, filter)
	case kindNeighbors:
		return collectNeighbors(ctx, c, filter)
	case kindSockets:
		c.metadata.Source = "linux/NETLINK_SOCK_DIAG+procfs"
		return collectSockets(ctx, c, filter)
	default:
		return nil, extension.Status(v1.Code_UNSUPPORTED, "unknown network probe")
	}
}

func (c *collection) uniqueRecords(records []*v1.Record) []*v1.Record {
	if len(records) > maxRecords {
		records = records[:maxRecords]
		c.membershipIncomplete = true
		c.issues.add("network output reached the 65536-record limit")
	}
	slices.SortFunc(records, func(a, b *v1.Record) int { return cmp.Compare(a.GetId(), b.GetId()) })
	// A duplicate native identity cannot be represented as two independent
	// resources. Keep one and report the ambiguity instead of emitting bad IDs.
	unique := records[:0]
	for _, record := range records {
		if len(unique) != 0 && unique[len(unique)-1].GetId() == record.GetId() {
			c.membershipIncomplete = true
			c.issues.add("duplicate native network identities were observed; snapshot requires resynchronization")
			continue
		}
		unique = append(unique, record)
	}
	return unique
}

func (p *probe) snapshot(c *collection, records []*v1.Record, start int64) *v1.Batch {
	complete := c.successful > 0 && !c.membershipIncomplete
	c.metadata.EnumerationComplete = &complete
	c.metadata.Partial = len(c.issues.values) != 0
	c.metadata.Limitations = c.issues.values
	state := v1.SyncState_SYNCHRONIZED
	if c.metadata.GetPartial() {
		state = v1.SyncState_PARTIAL
	}
	if p.kind == kindSockets {
		c.metadata.Limitations = append(
			c.metadata.GetLimitations(),
			"ownership covers stable same-network-namespace processes visible through mounted procfs; hidden tasks and cross-namespace references are not resolved",
		)
	}
	return &v1.Batch{
		Metadata:                c.metadata,
		Records:                 records,
		Kind:                    v1.EventKind_SNAPSHOT,
		SyncState:               state,
		CollectionStartUnixNano: start,
		CollectionEndUnixNano:   time.Now().UnixNano(),
		SourceType:              "sampled",
	}
}

func closeCollectionSession(s *netlinkSession, c *collection) {
	if err := s.close(); err != nil {
		c.issues.add(dumpIssue("close network netlink socket", err))
	}
}

func readIdentityFile(path string) string {
	data, err := readSmallFile(path, maxIdentityFileBytes)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func readHostID() string {
	if identity := readIdentityFile("/etc/machine-id"); identity != "" {
		return strings.ToLower(identity)
	}
	return strings.ToLower(readIdentityFile("/var/lib/dbus/machine-id"))
}

func collectInterfaces(ctx context.Context, c *collection, filter *networkFilter) ([]*v1.Record, error) {
	s := newNetlinkSession(ctx, unix.NETLINK_ROUTE)
	defer closeCollectionSession(s, c)
	interfaces := make(map[uint32]*v1.Interface)
	var request [ifInfoRequestSize]byte
	dumpErr := s.dump(rtmGetLink, request[:], func(kind uint16, body []byte) error {
		if kind != rtmNewLink {
			return errMalformed
		}
		item, hasStats, decodeErr := decodeLink(body, c.metadata.GetNamespace(), !filter.countersOnly)
		if decodeErr != nil {
			return decodeErr
		}
		if !hasStats {
			c.issues.add("some interface counters were unavailable in netlink statistics attributes")
		}
		if interfaces[item.GetIndex()] != nil {
			c.membershipIncomplete = true
			c.issues.add("interface indices changed during the native link dump")
			return nil
		}
		interfaces[item.GetIndex()] = item
		return nil
	})
	if resultErr := c.result("interface dump", dumpErr); resultErr != nil {
		return nil, resultErr
	}
	if !filter.countersOnly {
		if err := dumpInterfaceAddresses(s, c, interfaces, filter); err != nil {
			return nil, err
		}
	}
	out := make([]*v1.Record, 0, len(interfaces))
	for _, item := range interfaces {
		slices.Sort(item.GetAddresses())
		matches := !filter.address.IsValid() && !filter.prefix.IsValid() ||
			slices.ContainsFunc(item.GetAddresses(), filter.matchesAddress)
		if matches {
			if !filter.countersOnly {
				item.LinkSpeedBitsPerSecond, item.Duplex = linuxLinkProperties("/sys/class/net", item, linkDuplex)
			}
			out = append(out, &v1.Record{
				Id:    c.metadata.GetNamespace() + "/interface/" + strconv.FormatUint(uint64(item.GetIndex()), 10),
				Value: &v1.Record_Interface{Interface: item},
			})
		}
	}
	return out, nil
}

func dumpInterfaceAddresses(
	s *netlinkSession,
	c *collection,
	interfaces map[uint32]*v1.Interface,
	filter *networkFilter,
) error {
	for _, family := range []byte{familyIPv4, familyIPv6} {
		var request [ifAddrRequestSize]byte
		request[0] = family
		dumpErr := s.dump(rtmGetAddr, request[:], func(kind uint16, body []byte) error {
			if kind != rtmNewAddr {
				return errMalformed
			}
			index, address, decodeErr := decodeAddress(body)
			if decodeErr != nil {
				return decodeErr
			}
			item := interfaces[index]
			if item == nil {
				if filter.address.IsValid() || filter.prefix.IsValid() {
					c.membershipIncomplete = true
				}
				c.issues.add(
					"an interface changed between link and address dumps; some addresses could not be attached",
				)
				return nil
			}
			item.Addresses = append(item.GetAddresses(), address)
			return nil
		})
		result := c.fieldResult
		if filter.address.IsValid() || filter.prefix.IsValid() {
			result = c.result
		}
		if resultErr := result(familyName(family)+" interface address dump", dumpErr); resultErr != nil {
			return resultErr
		}
	}
	return nil
}

func collectRoutes(ctx context.Context, c *collection, filter *networkFilter) ([]*v1.Record, error) {
	s := newNetlinkSession(ctx, unix.NETLINK_ROUTE)
	defer closeCollectionSession(s, c)
	var out []*v1.Record
	references := make(map[*v1.Record]uint32)
	for _, family := range []byte{familyIPv4, familyIPv6} {
		var dumpErr error
		out, dumpErr = dumpRouteFamily(s, c, family, out, references)
		if dumpErr != nil {
			return nil, dumpErr
		}
	}
	resolved, resolveErr := resolveRouteRecords(s, c, out, references)
	if resolveErr != nil {
		return nil, resolveErr
	}
	selected := resolved[:0]
	for _, record := range resolved {
		if filter.matchesRoute(record.GetRoute()) {
			selected = append(selected, record)
		}
	}
	return selected, nil
}

func dumpRouteFamily(
	s *netlinkSession,
	c *collection,
	family byte,
	out []*v1.Record,
	references map[*v1.Record]uint32,
) ([]*v1.Record, error) {
	var request [routeRequestSize]byte
	request[0] = family
	dumpErr := s.dump(rtmGetRoute, request[:], func(kind uint16, body []byte) error {
		if kind != rtmNewRoute {
			return errMalformed
		}
		decoded, decodeErr := decodeRoute(body, c.metadata.GetNamespace())
		if decodeErr != nil {
			return decodeErr
		}
		for _, record := range decoded.records {
			if len(out) >= maxRecords {
				return errRecordLimit
			}
			out = append(out, record)
			if decoded.nexthopID != 0 {
				references[record] = decoded.nexthopID
			}
		}
		return nil
	})
	return out, c.result(familyName(family)+" route dump", dumpErr)
}

func collectNeighbors(ctx context.Context, c *collection, filter *networkFilter) ([]*v1.Record, error) {
	s := newNetlinkSession(ctx, unix.NETLINK_ROUTE)
	defer closeCollectionSession(s, c)
	var out []*v1.Record
	for _, family := range []byte{familyIPv4, familyIPv6} {
		var request [neighborRequestSize]byte
		request[0] = family
		dumpErr := s.dump(rtmGetNeighbor, request[:], func(kind uint16, body []byte) error {
			if kind != rtmNewNeighbor {
				return errMalformed
			}
			item, decodeErr := decodeNeighbor(body, c.metadata.GetNamespace())
			if decodeErr != nil {
				return decodeErr
			}
			if !filter.matchesNeighbor(item) {
				return nil
			}
			identity := item.GetNamespace() + "/" + strconv.FormatUint(uint64(item.GetInterfaceIndex()), 10) +
				"/" + item.GetAddress()
			out = append(
				out,
				&v1.Record{Id: stableID("neighbor", identity), Value: &v1.Record_Neighbor{Neighbor: item}},
			)
			return nil
		})
		if resultErr := c.result(familyName(family)+" neighbor dump", dumpErr); resultErr != nil {
			return nil, resultErr
		}
	}
	return out, nil
}

func (f *networkFilter) matchesNeighbor(item *v1.Neighbor) bool {
	if f.state == "" {
		return f.matchesAddress(item.GetAddress())
	}
	for state := range strings.SplitSeq(item.GetState(), "|") {
		if state == f.state {
			return f.matchesAddress(item.GetAddress())
		}
	}
	return false
}

func dumpSocketMessages(
	s *netlinkSession,
	c *collection,
	filter *networkFilter,
	visit func(string, []byte) error,
) error {
	for _, protocol := range []string{socketProtocolTCP, socketProtocolUDP} {
		if filter.protocol != "" && protocol != filter.protocol {
			continue
		}
		for _, family := range []byte{familyIPv4, familyIPv6} {
			if filter.family != "" && filter.family != familyName(family) {
				continue
			}
			if err := dumpSocketFamily(s, c, protocol, family, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func dumpSocketFamily(
	s *netlinkSession,
	c *collection,
	protocol string,
	family byte,
	visit func(string, []byte) error,
) error {
	var request [socketDiagRequestSize]byte // inet_diag_req_v2
	request[0] = family
	request[1] = unix.IPPROTO_TCP
	if protocol == socketProtocolUDP {
		request[1] = unix.IPPROTO_UDP
	}
	// idiag_states includes every state. No byte counters are requested.
	binary.NativeEndian.PutUint32(request[4:8], ^uint32(0))
	binary.NativeEndian.PutUint64(request[48:56], ^uint64(0)) // INET_DIAG_NOCOOKIE in the request only
	dumpErr := s.dump(sockDiagByFamily, request[:], func(kind uint16, body []byte) error {
		if kind != sockDiagByFamily {
			return errMalformed
		}
		return visit(protocol, body)
	})
	// Missing per-protocol diagnostic kernel modules return ENOENT;
	// this describes a missing facility, not a vanished socket.
	if errors.Is(dumpErr, unix.ENOENT) {
		dumpErr = unix.EPROTONOSUPPORT
	}
	return c.result(protocol+" "+familyName(family)+" socket dump", dumpErr)
}

func collectSockets(ctx context.Context, c *collection, filter *networkFilter) ([]*v1.Record, error) {
	s := newNetlinkSession(ctx, unix.NETLINK_SOCK_DIAG)
	defer closeCollectionSession(s, c)
	sockets, dumpErr := readSockets(s, c, filter)
	if dumpErr != nil {
		return nil, dumpErr
	}
	if len(sockets) == 0 {
		return nil, nil
	}
	targets := make(map[uint64]struct{}, len(sockets))
	for _, item := range sockets {
		if item.GetInode() != 0 {
			targets[item.GetInode()] = struct{}{}
		}
	}
	owners, scanErr := scanOwners(
		ctx,
		"/proc",
		c.metadata.GetNamespace(),
		c.metadata.GetHostId(),
		c.metadata.GetBootId(),
		targets,
		ownershipLimits{processes: maxRecords, tasks: maxRecords, fds: maxFDEntries, references: maxOwnerRefs},
	)
	if scanErr != nil {
		return nil, nativeError(scanErr, "socket ownership scan")
	}
	c.issues.merge(owners.issues)
	confirmed, verifyErr := confirmSocketLifetimes(s, c, filter, sockets)
	if verifyErr != nil {
		return nil, verifyErr
	}
	return c.socketRecords(filter, sockets, owners, confirmed), nil
}

func (c *collection) socketRecords(
	filter *networkFilter,
	sockets []*v1.Socket,
	owners ownershipResult,
	confirmed map[uint64]uint64,
) []*v1.Record {
	out := make([]*v1.Record, 0, len(sockets))
	for _, item := range sockets {
		if !attachOwners(item, owners, confirmed) {
			c.issues.add(
				"some socket lifetimes could not be revalidated or lacked a procfs inode; ownership is unknown",
			)
		}
		if !filter.matchesSocket(item) {
			if filter.pid != 0 && !item.GetOwnershipComplete() {
				c.membershipIncomplete = true
			}
			continue
		}
		out = append(out, &v1.Record{
			Id:    c.metadata.GetHostId() + "/" + c.metadata.GetBootId() + "/" + socketID(item),
			Value: &v1.Record_Socket{Socket: item},
		})
	}
	return out
}

func readSockets(s *netlinkSession, c *collection, filter *networkFilter) ([]*v1.Socket, error) {
	var sockets []*v1.Socket
	dumpErr := dumpSocketMessages(s, c, filter, func(protocol string, body []byte) error {
		item, decodeErr := decodeSocket(body, protocol, c.metadata.GetNamespace())
		if decodeErr != nil {
			return decodeErr
		}
		if item.GetCookie() == ^uint64(0) {
			c.membershipIncomplete = true
			c.issues.add(
				"some sockets lacked a kernel lifetime cookie and were omitted; endpoint-only identities are not used",
			)
			return nil
		}
		// PID filtering waits for the complete visible-process scan. Other
		// fields reduce stored targets without copying or weakening the filter.
		if filter.matchesSocketFields(item) {
			sockets = append(sockets, item)
		}
		return nil
	})
	return sockets, dumpErr
}

func confirmSocketLifetimes(
	s *netlinkSession,
	c *collection,
	filter *networkFilter,
	sockets []*v1.Socket,
) (map[uint64]uint64, error) {
	// A procfs inode alone can be reused between the diagnostic dump and FD
	// scan. Recheck lifetime cookies before attaching any process reference.
	s.messages = 0
	confirmed := make(map[uint64]uint64, len(sockets))
	wanted := make(map[uint64]struct{}, len(sockets))
	for _, item := range sockets {
		wanted[item.GetCookie()] = struct{}{}
	}
	verification := &collection{metadata: c.metadata}
	verifyErr := dumpSocketMessages(s, verification, filter, func(_ string, body []byte) error {
		_, cookie, inode, decodeErr := decodeSocketIdentity(body)
		if decodeErr != nil {
			return decodeErr
		}
		if _, ok := wanted[cookie]; ok {
			confirmed[cookie] = inode
		}
		return nil
	})
	c.issues.merge(verification.issues)
	c.membershipIncomplete = c.membershipIncomplete || verification.membershipIncomplete
	return confirmed, verifyErr
}

func (p *probe) capability(ctx context.Context) *v1.Capability {
	batch, err := p.Collect(ctx, nil)
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Source:      "native Linux netlink",
		Status:      v1.CapabilityStatus_AVAILABLE,
	}
	if err != nil {
		capability.Status = v1.CapabilityStatus_FAILED
		if status, ok := errors.AsType[*extension.Error](err); ok {
			capability.Status = networkCapabilityStatus(status.Code)
		}
		capability.Reason = err.Error()
		capability.Remediation = "allow the required netlink family and procfs reads; no automatic elevation or namespace entry is attempted"
	} else if batch.GetMetadata().GetPartial() {
		capability.Status = v1.CapabilityStatus_DEGRADED
		capability.Reason = strings.Join(batch.GetMetadata().GetLimitations(), "; ")
	}
	return capability
}

func networkCapabilityStatus(code v1.Code) v1.CapabilityStatus {
	switch code {
	case v1.Code_UNSUPPORTED:
		return v1.CapabilityStatus_UNSUPPORTED_KERNEL
	case v1.Code_PERMISSION_DENIED:
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED
	case v1.Code_RESOURCE_EXHAUSTED:
		return v1.CapabilityStatus_RESOURCE_LIMIT
	case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED, v1.Code_NOT_FOUND,
		v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY, v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED,
		v1.Code_INTERNAL, v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED,
		v1.Code_INCOMPATIBLE_VERSION:
		return v1.CapabilityStatus_FAILED
	default:
		return v1.CapabilityStatus_FAILED
	}
}
