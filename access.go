package main

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

var accessTeamName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var errAccessKey = errors.New("Cloudflare Access 签名公钥不可用")

type accessVerifier struct {
	issuer, audience string
	client           *http.Client
	mu               sync.Mutex
	keys             map[string]*rsa.PublicKey
	expires, retryAt time.Time
}

func (v *accessVerifier) valid(ctx context.Context, raw string) bool {
	if len(raw) == 0 || len(raw) > 16<<10 {
		return false
	}
	token, err := jwt.Parse(raw, func(token *jwt.Token) (any, error) {
		// Reject tokens for other applications before fetching signing keys.
		if err := jwt.NewValidator(jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience), jwt.WithExpirationRequired()).Validate(token.Claims); err != nil {
			return nil, err
		}
		kid, _ := token.Header["kid"].(string)
		if kid == "" {
			return nil, errAccessKey
		}
		return v.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(v.issuer), jwt.WithAudience(v.audience), jwt.WithExpirationRequired())
	return err == nil && token.Valid
}

func (v *accessVerifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if key := v.keys[kid]; key != nil && now.Before(v.expires) {
		return key, nil
	}
	if now.Before(v.retryAt) {
		return nil, errAccessKey
	}
	v.retryAt = now.Add(30 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.issuer+"/cdn-cgi/access/certs", nil)
	if err != nil {
		return nil, errAccessKey
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, errAccessKey
	}
	defer resp.Body.Close()
	var jwks struct {
		Keys []struct{ Kid, Kty, Alg, N, E string } `json:"keys"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&jwks) != nil {
		return nil, errAccessKey
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, item := range jwks.Keys {
		if item.Kid == "" || item.Kty != "RSA" || (item.Alg != "" && item.Alg != "RS256") {
			continue
		}
		modulus, nErr := base64.RawURLEncoding.DecodeString(item.N)
		exponent, eErr := base64.RawURLEncoding.DecodeString(item.E)
		n, e := new(big.Int).SetBytes(modulus), new(big.Int).SetBytes(exponent)
		if nErr == nil && eErr == nil && n.BitLen() >= 2048 && e.BitLen() <= 31 && e.Int64() >= 3 {
			keys[item.Kid] = &rsa.PublicKey{N: n, E: int(e.Int64())}
		}
	}
	if len(keys) != 0 {
		v.keys, v.expires = keys, now.Add(30*time.Minute)
	}
	if key := keys[kid]; key != nil {
		return key, nil
	}
	return nil, errAccessKey
}
