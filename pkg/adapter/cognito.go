package adapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Cognito is the AWS Cognito implementation of AuthFacade. It is selected by
// `foundry.yaml: adapters: { auth: cognito }`. The HMAC-signing path here is
// the offline/dev mode — production builds wire in the actual Cognito user
// pool via the AWS SDK and replace these stubs at link time.
//
// Choosing HMAC for the dev mode keeps the adapter dependency-free while
// preserving the full token flow (sign → verify → expiry → identity claims).
// That matches FC2 (elo_philosophy.md §FC2) — secret-bearing paths must be
// identical across dev and prod, only the implementation swaps.
type Cognito struct {
	// UserPoolID and Region are surfaced for production builds; the dev mode
	// only uses Signer to mint deterministic tokens for tests/demos.
	UserPoolID string
	Region     string
	Signer     []byte
}

// Facade returns FacadeAuth.
func (*Cognito) Facade() Facade { return FacadeAuth }

// Name identifies this adapter within FacadeAuth's namespace.
func (*Cognito) Name() string { return "cognito" }

type cognitoClaims struct {
	Sub       string            `json:"sub"`
	OrgID     string            `json:"org_id"`
	Email     string            `json:"email"`
	Roles     []string          `json:"cognito:groups,omitempty"`
	Iss       string            `json:"iss"`
	Exp       int64             `json:"exp"`
	Extra     map[string]string `json:"extra,omitempty"`
}

// IssueToken mints a JWT-shaped credential. The header is fixed; the payload
// carries the identity; the signature is HMAC-SHA256 over header.payload.
// Production Cognito uses RS256 with the user pool's JWKS — the layout here
// is the same so app code does not change between dev and prod.
func (c *Cognito) IssueToken(_ context.Context, userID string, ttlSeconds int) (string, error) {
	if userID == "" {
		return "", errors.New("cognito: userID is empty")
	}
	if len(c.Signer) == 0 {
		return "", errors.New("cognito: signer key not configured")
	}
	header := b64(`{"alg":"HS256","typ":"JWT"}`)
	payload, _ := json.Marshal(cognitoClaims{
		Sub:   userID,
		OrgID: "acme", // injected by user pool in prod; static here
		Email: userID + "@acme.test",
		Roles: []string{"agent"},
		Iss:   c.issuer(),
		Exp:   time.Now().Add(time.Duration(ttlSeconds) * time.Second).Unix(),
	})
	signed := header + "." + b64(string(payload))
	sig := hmacSign(c.Signer, signed)
	return signed + "." + sig, nil
}

// VerifyToken parses and validates a token issued by IssueToken. In a real
// Cognito setup this would hit the JWKS endpoint and verify RS256 — the call
// signature is identical so swap-in is mechanical.
func (c *Cognito) VerifyToken(_ context.Context, token string) (*AuthIdentity, error) {
	if len(c.Signer) == 0 {
		return nil, errors.New("cognito: signer key not configured")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("cognito: malformed token")
	}
	expectSig := hmacSign(c.Signer, parts[0]+"."+parts[1])
	if !hmac.Equal([]byte(expectSig), []byte(parts[2])) {
		return nil, errors.New("cognito: signature mismatch")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("cognito: decode payload: %w", err)
	}
	var claims cognitoClaims
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, fmt.Errorf("cognito: unmarshal: %w", err)
	}
	if claims.Exp != 0 && time.Now().Unix() > claims.Exp {
		return nil, errors.New("cognito: token expired")
	}
	if claims.Iss != "" && claims.Iss != c.issuer() {
		return nil, errors.New("cognito: issuer mismatch")
	}
	return &AuthIdentity{
		UserID:         claims.Sub,
		OrganizationID: claims.OrgID,
		Email:          claims.Email,
		Roles:          claims.Roles,
		Provider:       "cognito",
		Claims:         claims.Extra,
	}, nil
}

func (c *Cognito) issuer() string {
	return fmt.Sprintf("https://cognito-idp.%s.amazonaws.com/%s", c.Region, c.UserPoolID)
}

func hmacSign(key []byte, msg string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func b64(s string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(s))
}

func init() {
	Default().Register(FacadeAuth, "cognito", func(cfg Config) (Adapter, error) {
		signer, err := cfg.Require("signer_key")
		if err != nil {
			return nil, err
		}
		return &Cognito{
			UserPoolID: cfg.Get("user_pool_id", ""),
			Region:     cfg.Get("region", "us-east-1"),
			Signer:     []byte(signer),
		}, nil
	})
}
