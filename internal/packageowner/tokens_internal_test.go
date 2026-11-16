//go:build darwin || linux

package packageowner

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAttemptBindsOwnerEpochActorProviderAndIntent(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	expires := time.Now().Add(5 * time.Minute)
	token, err := s.issueAttempt("intent", "native-actor", "provider", expires)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.verifyAttempt(token, "intent", "native-actor", "provider", time.Now()); err != nil {
		t.Fatal(err)
	}

	for _, binding := range [][3]string{
		{"different-intent", "native-actor", "provider"},
		{"intent", "asserted-actor", "provider"},
		{"intent", "native-actor", "other-provider"},
	} {
		if err = s.verifyAttempt(token, binding[0], binding[1], binding[2], time.Now()); err == nil {
			t.Fatal("attempt authorized a different typed binding")
		}
	}

	other := newStoreTest(t)
	if err = other.verifyAttempt(token, "intent", "native-actor", "provider", time.Now()); err == nil {
		t.Fatal("attempt authorized another owner epoch")
	}

	reopened, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if err = reopened.verifyAttempt(token, "intent", "native-actor", "provider", time.Now()); err != nil {
		t.Fatalf("restart lost promised token: %v", err)
	}
}

func TestAttemptExistingAdmissionPrecedesExpiry(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	record := storeTestRecord(t, s, &identity, "admitted")
	if err := s.createJob(record); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Hour)
	if err := s.verifyAttempt(record.Proposal.GetAttemptToken(), record.Receipt.GetIntentDigest(),
		record.Receipt.GetAuthenticatedActor(), identity.ProviderID, now); err != nil {
		t.Fatalf("retained admission disappeared after token expiry: %v", err)
	}
	found, err := s.findAttempt(attemptDigest(record.Proposal.GetAttemptToken()))
	if err != nil {
		t.Fatal(err)
	}
	if found.Receipt.GetRef().GetJobId() != "admitted" {
		t.Fatal("attempt lookup returned wrong job")
	}

	absent, err := s.issueAttempt("other-intent", "native-actor", identity.ProviderID, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.verifyAttempt(absent, "other-intent", "native-actor", identity.ProviderID, now); err == nil {
		t.Fatal("expired absent attempt authorized replay")
	}
	if _, err = s.findAttempt(attemptDigest(absent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent attempt invented a durable admission: %v", err)
	}
}

func TestAttemptRejectsTamperingAndNoncanonicalAuthentication(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	token, err := s.issueAttempt("intent", "actor", "provider", time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := len(parts[2]) - 1
	position := strings.IndexByte(alphabet, parts[2][last])
	if position < 0 || position%4 != 0 {
		t.Fatal("unexpected canonical MAC encoding")
	}
	parts[2] = parts[2][:last] + string(alphabet[position+1])
	alias := strings.Join(parts, ".")
	if attemptDigest(alias) == attemptDigest(token) {
		t.Fatal("test alias did not change attempt key")
	}
	if err = s.verifyAttempt(alias, "intent", "actor", "provider", time.Now()); err == nil {
		t.Fatal("noncanonical MAC spelling created a second authenticated attempt key")
	}

	for _, invalid := range []string{"", "caller-key", token + "=", strings.Repeat("x", storeAttemptMaxBytes+1)} {
		if err = s.verifyAttempt(invalid, "intent", "actor", "provider", time.Now()); err == nil {
			t.Fatal("malformed or caller-issued attempt accepted")
		}
	}
}

func TestRetentionNeverErasesLivePromiseOrAmbiguousJob(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	expired := storeTestRecord(t, s, &identity, "expired-terminal")
	if err := s.createJob(expired); err != nil {
		t.Fatal(err)
	}
	settleStoreTest(t, s, "expired-terminal", false, false)

	live := storeTestRecord(t, s, &identity, "live-terminal")
	liveExpiry := time.Now().Add(2 * time.Hour)
	token, err := s.issueAttempt(live.Receipt.GetIntentDigest(), live.Receipt.GetAuthenticatedActor(),
		identity.ProviderID, liveExpiry)
	if err != nil {
		t.Fatal(err)
	}
	live.Proposal.AttemptToken = token
	live.Proposal.AttemptTokenExpiresUnixNano = liveExpiry.UnixNano()
	live.Receipt.AttemptTokenDigest = attemptDigest(token)
	live.Receipt.AttemptTokenExpiresUnixNano = liveExpiry.UnixNano()
	if err = s.createJob(live); err != nil {
		t.Fatal(err)
	}
	settleStoreTest(t, s, "live-terminal", false, false)
	ambiguous := storeTestRecord(t, s, &identity, "ambiguous")
	if err = s.createJob(ambiguous); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(time.Hour)
	s.mu.Lock()
	err = s.withRegistry(func() error {
		pruned, pruneErr := s.pruneExpiredJobLocked(now)
		if pruneErr != nil {
			return pruneErr
		}
		if !pruned {
			return errors.New("expired settled job was not retired")
		}
		pruned, pruneErr = s.pruneExpiredJobLocked(now)
		if pruneErr != nil {
			return pruneErr
		}
		if pruned {
			return errors.New("live token promise or ambiguous job was retired")
		}
		return nil
	})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.readJob("expired-terminal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired terminal receipt remains: %v", err)
	}
	if _, err = s.readJob("live-terminal"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.readJob("ambiguous"); err != nil {
		t.Fatal(err)
	}
	if err = s.verifyAttempt(expired.Proposal.GetAttemptToken(), expired.Receipt.GetIntentDigest(),
		expired.Receipt.GetAuthenticatedActor(), identity.ProviderID, now); err == nil {
		t.Fatal("retired expired attempt authorized a second admission")
	}

	reopened, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatalf("retirement did not leave durable canonical layout: %v", err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
}
