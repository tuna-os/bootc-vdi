package scan

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Signer is who must have signed an image, as Sigstore knows them.
type Signer struct {
	Identity     string   // of the certificate, such as the address of a workflow
	Issuer       string   // who vouches for that identity
	Attestations []string // types that the signer must have added, such as spdxjson
	// TrustedRoot is a file with the keys of Sigstore. Empty: cosign gets them.
	TrustedRoot string
}

// Check says whether the signer is complete. An empty one is: it checks nothing.
func (s Signer) Check() error {
	switch {
	case (s.Identity == "") != (s.Issuer == ""):
		return errors.New("--signer-identity and --signer-issuer go together")
	case s.Identity == "" && len(s.Attestations) > 0:
		return errors.New("--attestation needs --signer-identity and --signer-issuer: anybody can attest something")
	case s.Identity == "" && s.TrustedRoot != "":
		return errors.New("--trusted-root needs --signer-identity and --signer-issuer: without them, no signature is checked")
	}
	return nil
}

// Verify fails unless the signer signed the image and attested all that is asked for.
// The image must have its digest. A tag could name another image than the scanned one.
func (s Signer) Verify(ctx context.Context, cosign func(ctx context.Context, args ...string) ([]byte, error), image string) error {
	if !strings.Contains(image, "@") {
		return fmt.Errorf("the scanner gave no digest for %s, so nobody can say who signed it", image)
	}
	who := []string{"--certificate-identity=" + s.Identity, "--certificate-oidc-issuer=" + s.Issuer}
	if s.TrustedRoot != "" {
		who = append(who, "--trusted-root="+s.TrustedRoot)
	}
	who = append(who, image)
	if _, err := cosign(ctx, append([]string{"verify"}, who...)...); err != nil {
		return fmt.Errorf("no good signature of %s: %w", s.Identity, err)
	}
	for _, kind := range s.Attestations {
		if _, err := cosign(ctx, append([]string{"verify-attestation", "--type=" + kind}, who...)...); err != nil {
			return fmt.Errorf("no good %s attestation of %s: %w", kind, s.Identity, err)
		}
	}
	return nil
}
