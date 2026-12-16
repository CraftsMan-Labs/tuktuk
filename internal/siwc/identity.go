package siwc

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"
)

var errIdentity = errors.New("OpenAI did not verify the selected ChatGPT identity")

type claims struct {
	Issuer          string         `json:"iss"`
	Audience        jsontext.Value `json:"aud"`
	AuthorizedParty string         `json:"azp"`
	Subject         string         `json:"sub"`
	Nonce           string         `json:"nonce"`
	Email           string         `json:"email"`
	Expires         int64          `json:"exp"`
	Issued          int64          `json:"iat"`
	NotBefore       int64          `json:"nbf"`
	AccessHash      string         `json:"at_hash"`
}

type jwk struct {
	ID         string   `json:"kid"`
	Type       string   `json:"kty"`
	Algorithm  string   `json:"alg"`
	Use        string   `json:"use"`
	Operations []string `json:"key_ops"`
	Modulus    string   `json:"n"`
	Exponent   string   `json:"e"`
}

func (o oauth) verify(ctx context.Context, t tokenReply, clientID, nonce string) (claims, error) {
	header, rest, ok := strings.Cut(t.IDToken, ".")
	payload, signature, next := strings.Cut(rest, ".")
	if !ok || !next || len(t.IDToken) > 32<<10 {
		return claims{}, errIdentity
	}
	b64 := base64.RawURLEncoding.Strict()
	var h struct {
		Algorithm string   `json:"alg"`
		ID        string   `json:"kid"`
		Critical  []string `json:"crit"`
		Encoded   *bool    `json:"b64"`
	}
	b, err := b64.DecodeString(header)
	if err != nil || json.Unmarshal(b, &h) != nil || h.Algorithm != "RS256" || h.ID == "" ||
		len(h.Critical) != 0 || h.Encoded != nil && !*h.Encoded {
		return claims{}, errIdentity
	}
	sig, err := b64.DecodeString(signature)
	if err != nil || len(sig) < 256 || len(sig) > 1024 {
		return claims{}, errIdentity
	}
	pb, err := b64.DecodeString(payload)
	var c claims
	if err != nil || json.Unmarshal(pb, &c) != nil {
		return claims{}, errIdentity
	}
	// Fetch fresh published keys for each sign-in so a new key is usable immediately.
	b, status, err := o.request(ctx, jwksEndpoint, nil)
	var keys struct {
		Keys []jwk `json:"keys"`
	}
	if err != nil || status != http.StatusOK || json.Unmarshal(b, &keys) != nil {
		return claims{}, errIdentity
	}
	var key *rsa.PublicKey
	for _, j := range keys.Keys {
		if j.ID != h.ID {
			continue
		}
		if key != nil || j.Type != "RSA" || j.Algorithm != "" && j.Algorithm != "RS256" || j.Use != "" && j.Use != "sig" ||
			j.Operations != nil && !slices.Contains(j.Operations, "verify") || len(j.Modulus) > 1366 || len(j.Exponent) > 6 {
			return claims{}, errIdentity
		}
		n, errN := b64.DecodeString(j.Modulus)
		e, errE := b64.DecodeString(j.Exponent)
		if errN != nil || errE != nil || len(e) == 0 || len(e) > 4 || e[0] > 127 && len(e) == 4 {
			return claims{}, errIdentity
		}
		var exponent int
		for _, octet := range e {
			exponent = exponent<<8 | int(octet)
		}
		modulus := new(big.Int).SetBytes(n)
		if exponent < 3 || exponent%2 == 0 || modulus.BitLen() < 2048 || modulus.Bit(0) == 0 {
			return claims{}, errIdentity
		}
		key = &rsa.PublicKey{N: modulus, E: exponent}
	}
	digest := sha256.Sum256([]byte(t.IDToken[:len(header)+1+len(payload)]))
	if key == nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig) != nil || !c.valid(clientID, nonce, t.Access) {
		return claims{}, errIdentity
	}
	return c, nil
}

func (c claims) valid(clientID, nonce, access string) bool {
	now := time.Now().Unix()
	if c.Issuer != issuer || strings.TrimSpace(c.Subject) == "" || c.Expires <= now || c.Issued <= 0 || c.Issued > now+5 ||
		c.NotBefore > now+5 || c.Expires < c.Issued || nonce != "" && subtle.ConstantTimeCompare([]byte(c.Nonce), []byte(nonce)) != 1 ||
		c.AuthorizedParty != "" && c.AuthorizedParty != clientID {
		return false
	}
	var single string
	if json.Unmarshal(c.Audience, &single) == nil {
		if single != clientID {
			return false
		}
	} else {
		var many []string
		if json.Unmarshal(c.Audience, &many) != nil || len(many) != 1 || many[0] != clientID {
			return false
		}
	}
	if c.AccessHash != "" {
		if access == "" {
			return false
		}
		h := sha256.Sum256([]byte(access))
		return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(h[:sha256.Size/2])), []byte(c.AccessHash)) == 1
	}
	return true
}
