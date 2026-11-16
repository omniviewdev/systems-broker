package packageowner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	storeAttemptMaxBytes = 2048
	storeAttemptMaxLife  = 24 * time.Hour
	storeAttemptPrefix   = "po1"
)

type storeAttemptClaims struct {
	OwnerID  string `json:"owner_id"`
	Epoch    string `json:"epoch"`
	Intent   string `json:"intent"`
	Actor    string `json:"actor"`
	Provider string `json:"provider"`
	Expires  int64  `json:"expires"`
	Nonce    string `json:"nonce"`
}

func attemptDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func (s *store) issueAttempt(intentDigest, actor, provider string, expires time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !storeAttemptBindingValid(intentDigest, actor, provider) {
		return "", errors.New("package attempt intent, actor, or provider is invalid")
	}

	now := time.Now()
	if !expires.After(now) || expires.After(now.Add(storeAttemptMaxLife)) || expires.UnixNano() <= 0 {
		return "", errors.New("package attempt expiration is outside the supported promise window")
	}

	var token string
	err := s.withRegistry(func() error {
		var issueErr error
		token, issueErr = s.issueAttemptLocked(intentDigest, actor, provider, expires)
		return issueErr
	})
	return token, err
}

func (s *store) issueAttemptLocked(intent, actor, provider string, expires time.Time) (string, error) {
	if expires.UnixNano() <= s.metadata.ExpiryFloor {
		return "", errors.New("package attempt expiration precedes the durable expiry floor")
	}

	nonce, err := storeRandomID()
	if err != nil {
		return "", err
	}

	claims := storeAttemptClaims{
		OwnerID: s.metadata.OwnerID, Epoch: s.metadata.Epoch, Intent: intent,
		Actor: actor, Provider: provider, Expires: expires.UnixNano(), Nonce: nonce,
	}
	payload, err := json.Marshal(&claims)
	if err != nil {
		return "", fmt.Errorf("encode package attempt: %w", err)
	}

	body := storeAttemptPrefix + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = mac.Write([]byte(body))
	token := body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(token) > storeAttemptMaxBytes {
		return "", errors.New("package attempt token exceeds its size limit")
	}

	return token, nil
}

func (s *store) verifyAttempt(token, intentDigest, actor, provider string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.withRegistry(func() error {
		return s.verifyAttemptLocked(token, intentDigest, actor, provider, now)
	})
}

func (s *store) verifyAttemptLocked(token, intent, actor, provider string, now time.Time) error {
	if !storeAttemptBindingValid(intent, actor, provider) {
		return errors.New("package attempt intent, actor, or provider is invalid")
	}

	claims, err := s.parseAttempt(token)
	if err != nil {
		return err
	}

	if claims.OwnerID != s.metadata.OwnerID || claims.Epoch != s.metadata.Epoch ||
		claims.Intent != intent || claims.Actor != actor || claims.Provider != provider {
		return errors.New("package attempt does not authorize this owner, intent, actor, and provider")
	}

	// Retained admission is authoritative even after proposal/token expiry. No lookup can authorize replay.
	digest := attemptDigest(token)
	for position := range s.metadata.Jobs {
		index := &s.metadata.Jobs[position]
		if index.AttemptDigest != digest {
			continue
		}

		if index.IntentDigest != intent || index.Actor != actor || index.Provider != provider ||
			index.Expires != claims.Expires {
			return errors.New("package attempt conflicts with its durable admission")
		}

		_, err = s.readIndexedJob(index)
		return err
	}

	if max(now.UnixNano(), s.metadata.ExpiryFloor) >= claims.Expires {
		return errors.New("package attempt expired without a retained admission; replay is not authorized")
	}

	return nil
}

func (s *store) parseAttempt(token string) (*storeAttemptClaims, error) {
	if len(token) == 0 || len(token) > storeAttemptMaxBytes {
		return nil, errors.New("package attempt token size is invalid")
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] != storeAttemptPrefix {
		return nil, errors.New("package attempt token format is invalid")
	}

	provided, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(provided) != sha256.Size || base64.RawURLEncoding.EncodeToString(provided) != parts[2] {
		return nil, errors.New("package attempt authentication is invalid")
	}

	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return nil, errors.New("package attempt authentication is invalid")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || base64.RawURLEncoding.EncodeToString(payload) != parts[1] {
		return nil, errors.New("package attempt payload encoding is invalid")
	}

	var claims storeAttemptClaims
	if err = storeDecodeCanonical(payload, &claims); err != nil {
		return nil, err
	}

	if !storeValidID(claims.OwnerID) || !storeValidID(claims.Epoch) || !storeValidDigest(claims.Nonce) ||
		!storeAttemptBindingValid(claims.Intent, claims.Actor, claims.Provider) || claims.Expires <= 0 {
		return nil, errors.New("package attempt payload binding is invalid")
	}

	return &claims, nil
}

func storeAttemptBindingValid(intent, actor, provider string) bool {
	for _, value := range []string{intent, actor, provider} {
		if value == "" || len(value) > 256 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
	}

	return true
}
