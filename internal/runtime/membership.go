package runtime

import (
	"context"
	"slices"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	membershipUnavailable = "Prior membership confirmation failed; unproven records retained"
	membershipInvalid     = "Prior membership confirmation returned invalid identities; unproven records retained"
)

type membershipProof struct {
	absent     map[string]struct{}
	limitation string
}

func incompleteMembership(batch *v1.Batch) bool {
	return batch.GetMetadata().GetPartial() && !batch.GetMetadata().GetEnumerationComplete()
}

func confirmMembership(ctx context.Context, g *group, current, previous *snapshot) membershipProof {
	if previous == nil || !incompleteMembership(current.batch) {
		return membershipProof{}
	}
	source, ok := g.probe.(extension.MembershipProbe)
	if !ok {
		return membershipProof{}
	}
	candidates := missingMembershipRecords(previous, current)
	if len(candidates) == 0 {
		return membershipProof{}
	}
	if ctx.Err() != nil {
		return membershipProof{limitation: membershipUnavailable}
	}

	ids, err := source.ConfirmAbsent(ctx, g.request, candidates)
	absent, valid := validateMembershipProof(previous, current, len(candidates), ids)
	if !valid {
		return membershipProof{limitation: membershipInvalid}
	}

	proof := membershipProof{absent: absent}
	if err != nil {
		proof.limitation = membershipUnavailable
	}

	return proof
}

func missingMembershipRecords(previous, current *snapshot) []*v1.Record {
	var candidates []*v1.Record
	for _, record := range previous.batch.GetRecords() {
		if _, present := current.state[record.GetId()]; !present {
			candidates = append(candidates, record)
		}
	}

	return candidates
}

func validateMembershipProof(
	previous, current *snapshot,
	candidateCount int,
	ids []string,
) (map[string]struct{}, bool) {
	if len(ids) > candidateCount {
		return nil, false
	}
	if len(ids) == 0 {
		return nil, true
	}
	absent := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if previous.state[id] == nil || current.state[id] != nil {
			return nil, false
		}
		absent[id] = struct{}{}
	}

	return absent, true
}

func retainMissingRecords(current, previous *snapshot, absent map[string]struct{}) bool {
	retained := false
	for id, record := range previous.state {
		if _, present := current.state[id]; present {
			continue
		}
		if _, confirmed := absent[id]; confirmed {
			continue
		}
		if !retained {
			// A probe owns its original slice, including unused capacity.
			current.batch.Records = slices.Clone(current.batch.GetRecords())
			retained = true
		}
		if record.GetProcess().GetIconKey() != "" {
			// Retained membership does not prove the current executable image.
			record = proto.CloneOf(record)
			record.GetProcess().IconKey = ""
		}
		wireBytes := recordWireSize(record)
		current.bytes += wireBytes
		current.maxRecordWireBytes = max(current.maxRecordWireBytes, wireBytes)
		current.state[id] = record
		current.batch.Records = append(current.batch.GetRecords(), record)
	}

	return retained
}
