package sshauth

import (
	"crypto/rsa"
	"fmt"
	"slices"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// algorithmPolicy applies a target's configured algorithm lists. Lists only
// narrow the secure built-in sets; an algorithm outside them is never added.
type algorithmPolicy struct {
	publicKeys      []string
	caSignatures    []string
	requiredRSASize int
}

func newAlgorithmPolicy(target *sshtarget.Target) (*algorithmPolicy, error) {
	policy := &algorithmPolicy{requiredRSASize: target.RequiredRSASize}
	if len(target.PublicKeyAlgorithms) != 0 {
		auths := ssh.SupportedAlgorithms().PublicKeyAuths
		accepted := slices.Clone(auths)
		for _, algorithm := range auths {
			if certificate := certificateAlgorithm(algorithm); certificate != "" {
				accepted = append(accepted, certificate)
			}
		}
		var err error
		if policy.publicKeys, err = restrictAlgorithms(
			"PubkeyAcceptedAlgorithms", accepted, target.PublicKeyAlgorithms,
		); err != nil {
			return nil, err
		}
	}
	if len(target.CASignatureAlgorithms) != 0 {
		policy.caSignatures = slices.DeleteFunc(
			slices.Clone(target.CASignatureAlgorithms),
			func(algorithm string) bool {
				return !secureSignatureAlgorithm(algorithm)
			},
		)
		if len(policy.caSignatures) == 0 {
			return nil, fmt.Errorf("sshauth: none of the CASignatureAlgorithms %q is supported and secure",
				target.CASignatureAlgorithms)
		}
	}
	return policy, nil
}

// restrictAlgorithms keeps the configured algorithms that are also allowed,
// in the configured order. An empty list is unset and keeps the allowed set.
func restrictAlgorithms(option string, allowed, configured []string) ([]string, error) {
	if len(configured) == 0 {
		return allowed, nil
	}
	restricted := make([]string, 0, len(configured))
	for _, algorithm := range configured {
		if slices.Contains(allowed, algorithm) && !slices.Contains(restricted, algorithm) {
			restricted = append(restricted, algorithm)
		}
	}
	if len(restricted) == 0 {
		return nil, fmt.Errorf("sshauth: none of the %s algorithms %q is supported and secure", option, configured)
	}
	return restricted, nil
}

// filterAlgorithms keeps the allowed algorithms that are also configured, in
// the allowed order, which already prefers keys recorded for the host. An
// empty list is unset.
func filterAlgorithms(option string, allowed, configured []string) ([]string, error) {
	if len(configured) == 0 {
		return allowed, nil
	}
	filtered := slices.DeleteFunc(slices.Clone(allowed), func(algorithm string) bool {
		return !slices.Contains(configured, algorithm)
	})
	if len(filtered) == 0 {
		return nil, fmt.Errorf("sshauth: none of the %s algorithms %q is supported and secure", option, configured)
	}
	return filtered, nil
}

func applyAlgorithmLists(client *ssh.ClientConfig, target *sshtarget.Target) error {
	supported := ssh.SupportedAlgorithms()
	var err error
	if client.Ciphers, err = restrictAlgorithms("Ciphers", supported.Ciphers, target.Ciphers); err != nil {
		return err
	}
	if client.MACs, err = restrictAlgorithms("MACs", supported.MACs, target.MACs); err != nil {
		return err
	}
	if client.KeyExchanges, err = restrictAlgorithms(
		"KexAlgorithms", supported.KeyExchanges, target.KeyExchanges,
	); err != nil {
		return err
	}
	client.HostKeyAlgorithms, err = filterAlgorithms(
		"HostKeyAlgorithms", client.HostKeyAlgorithms, target.HostKeyAlgorithms,
	)
	return err
}

// hostKey refuses host keys that RequiredRSASize or CASignatureAlgorithms exclude.
func (p *algorithmPolicy) hostKey(public ssh.PublicKey) error {
	if certificate, certified := public.(*ssh.Certificate); certified {
		if p.caSignatures != nil && !slices.Contains(p.caSignatures, certificate.Signature.Format) {
			return fmt.Errorf("sshauth: host certificate signature %s is not in CASignatureAlgorithms",
				certificate.Signature.Format)
		}
		if err := p.rsaSize(certificate.SignatureKey); err != nil {
			return err
		}
	}
	return p.rsaSize(plainPublic(public))
}

func (p *algorithmPolicy) rsaSize(public ssh.PublicKey) error {
	if p.requiredRSASize == 0 || public == nil || public.Type() != ssh.KeyAlgoRSA {
		return nil
	}
	cryptoPublic, ok := public.(ssh.CryptoPublicKey)
	if !ok {
		return fmt.Errorf("sshauth: cannot check the RSA key size against RequiredRSASize %d", p.requiredRSASize)
	}
	rsaPublic, ok := cryptoPublic.CryptoPublicKey().(*rsa.PublicKey)
	if !ok || rsaPublic.N.BitLen() < p.requiredRSASize {
		return fmt.Errorf("sshauth: RSA key is smaller than RequiredRSASize %d bits", p.requiredRSASize)
	}
	return nil
}

// signers drops keys that RequiredRSASize excludes and limits each key to the
// signature algorithms that PubkeyAcceptedAlgorithms allows, as OpenSSH ignores
// such keys for user authentication. Each dropped key gets a hint that names it.
func (p *algorithmPolicy) signers(signers []ssh.Signer) ([]ssh.Signer, []string) {
	allowed := make([]ssh.Signer, 0, len(signers))
	var hints []string
	for _, signer := range signers {
		fingerprint := ssh.FingerprintSHA256(signer.PublicKey())
		if p.rsaSize(plainPublic(signer.PublicKey())) != nil {
			hints = append(hints, fmt.Sprintf("SSH key %s was not offered: it is smaller than RequiredRSASize %d bits",
				fingerprint, p.requiredRSASize))
			continue
		}
		if p.publicKeys == nil {
			allowed = append(allowed, signer)
			continue
		}
		multi, ok := signer.(ssh.MultiAlgorithmSigner)
		if !ok {
			hints = append(hints, fmt.Sprintf(
				"SSH key %s was not offered: its signature algorithms cannot be limited to PubkeyAcceptedAlgorithms",
				fingerprint))
			continue
		}
		_, certified := signer.PublicKey().(*ssh.Certificate)
		algorithms := slices.DeleteFunc(slices.Clone(multi.Algorithms()), func(algorithm string) bool {
			if certified {
				algorithm = certificateAlgorithm(algorithm)
			}
			return !slices.Contains(p.publicKeys, algorithm)
		})
		if len(algorithms) == 0 {
			hints = append(
				hints,
				fmt.Sprintf("SSH key %s was not offered: PubkeyAcceptedAlgorithms excludes its type %s",
					fingerprint, signer.PublicKey().Type()),
			)
			continue
		}
		allowed = append(allowed, &restrictedSigner{MultiAlgorithmSigner: multi, algorithms: algorithms})
	}
	return allowed, hints
}

// restrictedSigner offers only the accepted signature algorithms of a key.
type restrictedSigner struct {
	ssh.MultiAlgorithmSigner

	algorithms []string
}

func (s *restrictedSigner) Algorithms() []string { return s.algorithms }

// certificateAlgorithm names the certificate form of a signature algorithm.
func certificateAlgorithm(algorithm string) string {
	switch algorithm {
	case ssh.KeyAlgoRSASHA256:
		return ssh.CertAlgoRSASHA256v01
	case ssh.KeyAlgoRSASHA512:
		return ssh.CertAlgoRSASHA512v01
	case ssh.KeyAlgoECDSA256:
		return ssh.CertAlgoECDSA256v01
	case ssh.KeyAlgoECDSA384:
		return ssh.CertAlgoECDSA384v01
	case ssh.KeyAlgoECDSA521:
		return ssh.CertAlgoECDSA521v01
	case ssh.KeyAlgoSKECDSA256:
		return ssh.CertAlgoSKECDSA256v01
	case ssh.KeyAlgoED25519:
		return ssh.CertAlgoED25519v01
	case ssh.KeyAlgoSKED25519:
		return ssh.CertAlgoSKED25519v01
	case ssh.KeyAlgoMLDSA44:
		return ssh.CertAlgoMLDSA44v01Go
	case ssh.KeyAlgoMLDSA65:
		return ssh.CertAlgoMLDSA65v01Go
	case ssh.KeyAlgoMLDSA87:
		return ssh.CertAlgoMLDSA87v01Go
	default:
		return ""
	}
}
