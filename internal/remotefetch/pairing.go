package remotefetch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/pairing"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// Reserved sealed-storage prefixes. v1 holds an Ed25519 DPoP key; v2 holds the
// symmetric request key derived at pairing.
const (
	pairedCredentialPrefix   = "hikyo-paired-v1:"
	pairedCredentialPrefixV2 = "hikyo-paired-v2:"
	maxPairedCredential      = 8192
	maxPairingMessage        = 4096
	maxPairingHeaders        = 64 << 10
	pairingRedeemPath        = "/api/v1/auth/pairing/v2/redeem"
)

// Closed refusals of a v2 redemption. None of them is retried with anything
// weaker: there is no v1 client.
var (
	ErrPairingRefused     = errors.New("remotefetch: the remote refused the pairing")
	ErrPairingUnsupported = errors.New("remotefetch: the remote does not offer pairing protocol v2")
	ErrPairingLimited     = errors.New("remotefetch: the remote is limiting pairing requests")
	ErrPairingUnavailable = errors.New("remotefetch: the remote is temporarily unavailable")
)

// errRemoteUnproven refuses an answer that does not prove the pairing key over
// this connection.
var errRemoteUnproven = fmt.Errorf("remotefetch: the remote did not prove the pairing on this connection: %w", pairing.ErrInvalidProof)

type pairedCredential struct {
	Version    int    `json:"version"`
	Token      string `json:"token"`
	PrivateKey []byte `json:"private_key,omitempty"`
	RequestKey []byte `json:"request_key,omitempty"`
}

// EncodePairedCredentialV2 creates the v2 sealed-storage payload.
func EncodePairedCredentialV2(token string, requestKey []byte) (string, error) {
	if token == "" || len(requestKey) != 32 {
		return "", pairing.ErrInvalidProof
	}
	return encodePaired(pairedCredentialPrefixV2, pairedCredential{Version: 2, Token: token, RequestKey: requestKey})
}

func encodePaired(prefix string, stored pairedCredential) (string, error) {
	raw, err := json.Marshal(stored, jsonwire.Stable)
	if err != nil {
		return "", err
	}
	defer crypto.Zero(raw)
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// The kinds of stored directory credential, as the API reports them. A remote
// stored before the kind was recorded is KindUnknown until a list or show reads it, and
// one holding a pairing this build cannot read stays so.
const (
	KindUnknown   = "unknown"
	KindStatic    = "static"
	KindPairingV1 = "pairing-v1"
	KindPairingV2 = "pairing-v2"
)

// CredentialKind classifies a stored credential by the same prefix the client
// sends it by. It informs the operator; nothing may decide access by it.
func CredentialKind(credential string) string {
	switch {
	case LegacyPairedCredential(credential):
		return KindPairingV1
	case strings.HasPrefix(credential, pairedCredentialPrefixV2):
		return KindPairingV2
	}
	// The client never sends a paired value as a bearer, so one of a form
	// this build does not read is not a static credential.
	if strings.HasPrefix(credential, "hikyo-paired-") {
		return KindUnknown
	}
	return KindStatic
}

// LegacyPairedCredential reports a stored protocol v1 pairing.
func LegacyPairedCredential(credential string) bool {
	return strings.HasPrefix(credential, pairedCredentialPrefix)
}

// sendDirectory sends the one directory request under the stored credential.
// Static bearers and v1 pairings travel the pinned transport. A v2 pairing is
// authenticated per connection by the pairing key instead of the pin. The
// reserved prefix makes malformed or unknown paired state an error instead of a
// bearer fallback. The returned function releases the connection.
func (c *Client) sendDirectory(req *http.Request, pin, credential string) (*http.Response, func(), error) {
	if !strings.HasPrefix(credential, "hikyo-paired-") {
		req.Header.Set("Authorization", "Bearer "+credential)
		return c.sendPinned(req, pin)
	}
	stored, err := parsePairedCredential(credential)
	if err != nil {
		return nil, nil, err
	}
	defer func() { crypto.Zero(stored.PrivateKey); crypto.Zero(stored.RequestKey) }()
	req.Header.Set("Authorization", "DPoP "+stored.Token)
	if stored.Version == 2 {
		return c.sendPaired(req, stored)
	}
	proof, err := pairing.GenerateDPoP(ed25519.PrivateKey(stored.PrivateKey), pairing.DPoPClaims{Method: req.Method, URL: req.URL.String(), AccessToken: stored.Token, IssuedAt: time.Now().UTC()})
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("DPoP", proof)
	return c.sendPinned(req, pin)
}

func (c *Client) sendPinned(req *http.Request, pin string) (*http.Response, func(), error) {
	resp, err := c.httpClient(pin).Do(req)
	if err != nil {
		return nil, nil, err
	}
	return resp, func() { _ = resp.Body.Close() }, nil
}

func parsePairedCredential(credential string) (pairedCredential, error) {
	prefix, version := pairedCredentialPrefixV2, 2
	if LegacyPairedCredential(credential) {
		prefix, version = pairedCredentialPrefix, 1
	}
	var stored pairedCredential
	if !strings.HasPrefix(credential, prefix) || len(credential) > maxPairedCredential {
		return stored, pairing.ErrInvalidProof
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(credential, prefix))
	if err != nil {
		return stored, pairing.ErrInvalidProof
	}
	defer crypto.Zero(raw)
	if json.Unmarshal(raw, &stored, json.RejectUnknownMembers(true)) != nil || stored.Version != version || stored.Token == "" ||
		version == 1 && (len(stored.PrivateKey) != ed25519.PrivateKeySize || stored.RequestKey != nil) ||
		version == 2 && (len(stored.RequestKey) != 32 || stored.PrivateKey != nil) {
		return pairedCredential{}, pairing.ErrInvalidProof
	}
	return stored, nil
}

// sendPaired performs mutual authentication on one connection: the request
// carries a proof over this connection's exporter value, and a successful
// answer counts only with the remote's proof over the same value.
func (c *Client) sendPaired(req *http.Request, stored pairedCredential) (*http.Response, func(), error) {
	// The certificate is not the authenticator here. Whoever terminates TLS
	// without the pairing key learns a token that is useless alone, and cannot
	// produce the response proof for its own connection.
	config := &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- authenticated by the exporter-bound pairing proof
	var binding []byte
	var proof string
	resp, release, err := c.channelBound(req.Context(), req.URL, config, c.cfg.ResponseCap, func(exported []byte) (*http.Request, error) {
		binding = exported
		var err error
		proof, err = pairing.GenerateRequestProof(stored.RequestKey, pairing.RequestClaims{Method: req.Method, URL: req.URL.String(), AccessToken: stored.Token, IssuedAt: time.Now().UTC(), Binding: binding})
		req.Header.Set("DPoP", proof)
		return req, err
	})
	if err != nil {
		return nil, nil, err
	}
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		release()
		return nil, nil, errRedirect
	case resp.StatusCode == http.StatusOK:
		// Nothing else in the answer is used until the proof in it verifies.
		body, err := io.ReadAll(io.LimitReader(resp.Body, c.cfg.ResponseCap+1))
		if err != nil {
			release()
			return nil, nil, fmt.Errorf("remotefetch: pairing transport failed: %w", err)
		}
		var answer struct {
			Proof string `json:"pairing_proof"`
		}
		if int64(len(body)) > c.cfg.ResponseCap {
			release()
			return nil, nil, fmt.Errorf("remotefetch: response exceeds the %d-byte cap", c.cfg.ResponseCap)
		}
		if json.Unmarshal(body, &answer) != nil || pairing.VerifyResponseProof(answer.Proof, stored.RequestKey, binding, proof) != nil {
			release()
			return nil, nil, errRemoteUnproven
		}
		resp.Body = struct {
			io.Reader
			io.Closer
		}{bytes.NewReader(body), resp.Body}
	}
	return resp, release, nil
}

// ASCIIHost is the form in which pairing dials a host, sends it as SNI and
// verifies it. As the pinned transport does, only an internationalized name is
// converted; ASCII names and IP literals pass unchanged.
func ASCIIHost(host string) (string, error) {
	if !strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return host, nil
	}
	return idna.Lookup.ToASCII(host)
}

// channelBound sends one request on a strict TLS connection it owns. The
// request depends on that connection's exporter value, so build runs after the
// handshake and the pooled transport cannot be used. The returned function
// releases the connection.
func (c *Client) channelBound(ctx context.Context, target *url.URL, config *tls.Config, bodyCap int64, build func(binding []byte) (*http.Request, error)) (*http.Response, func(), error) {
	host, err := ASCIIHost(target.Hostname())
	if err != nil {
		return nil, nil, fmt.Errorf("remotefetch: pairing transport failed: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Deadline)
	port := target.Port()
	if port == "" {
		port = "443"
	}
	conn, err := c.dial(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("remotefetch: pairing transport failed: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	release := func() { stop(); cancel(); _ = conn.Close() }
	resp, err := func() (*http.Response, error) {
		config.ServerName = host
		tlspolicy.ProfileStrict.Apply(config)
		secure := tls.Client(conn, config)
		deadline, _ := ctx.Deadline()
		if err := secure.SetDeadline(deadline); err != nil {
			return nil, err
		}
		if err := secure.HandshakeContext(ctx); err != nil {
			if errors.Is(err, ErrPinMismatch) {
				return nil, ErrPinMismatch
			}
			return nil, fmt.Errorf("%w: handshake failed: %w", pairing.ErrChannel, err)
		}
		state := secure.ConnectionState()
		binding, err := pairing.ChannelBinding(&state)
		if err != nil {
			return nil, err
		}
		req, err := build(binding)
		if err != nil {
			return nil, err
		}
		req.Close = true
		if err := req.Write(secure); err != nil {
			return nil, fmt.Errorf("remotefetch: pairing transport failed: %w", err)
		}
		// Headers have their own budget; the body then gets its cap plus the
		// same allowance again for chunk framing and trailers. A 1xx or any
		// other unexpected status is classified as it stands.
		bounded := &headerReader{Reader: secure, remaining: maxPairingHeaders, bounded: true}
		resp, err := http.ReadResponse(bufio.NewReader(bounded), req)
		if err != nil {
			return nil, fmt.Errorf("remotefetch: pairing transport failed: %w", err)
		}
		bounded.remaining = bodyCap + maxPairingHeaders + 1
		return resp, nil
	}()
	if err != nil {
		release()
		return nil, nil, err
	}
	// The connection goes first: closing an unread body would otherwise drain
	// whatever the remote is still trickling.
	return resp, func() { release(); _ = resp.Body.Close() }, nil
}

// PairingRedeem performs the single v2 redemption request on one strict TLS
// connection it owns. The body depends on that connection's exporter value, so
// message is called after the handshake.
func (c *Client) PairingRedeem(ctx context.Context, origin, pin string, message func(channelBinding []byte) (any, error), out any) error {
	canonical, err := CanonicalRemoteURL(origin)
	if err != nil {
		return err
	}
	target, err := url.Parse(canonical + pairingRedeemPath)
	if err != nil {
		return err
	}
	resp, release, err := c.channelBound(ctx, target, pinnedTLS(pin), maxPairingMessage, func(binding []byte) (*http.Request, error) {
		input, err := message(binding)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(input, jsonwire.Stable)
		if err != nil {
			return nil, err
		}
		if len(raw) > maxPairingMessage {
			return nil, errors.New("remotefetch: pairing message exceeds request cap")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer release()
	switch resp.StatusCode {
	case http.StatusCreated:
	case http.StatusConflict:
		return fmt.Errorf("%w: refused by the remote", pairing.ErrChannel)
	case http.StatusNotFound:
		return ErrPairingUnsupported
	case http.StatusTooManyRequests:
		return ErrPairingLimited
	case http.StatusServiceUnavailable:
		return ErrPairingUnavailable
	default:
		return fmt.Errorf("%w with status %d", ErrPairingRefused, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPairingMessage+1))
	if err != nil {
		return err
	}
	if len(body) > maxPairingMessage {
		return errors.New("remotefetch: pairing response exceeds cap")
	}
	dec := jsontext.NewDecoder(bytes.NewReader(body))
	if err := json.UnmarshalDecode(dec, out, json.RejectUnknownMembers(true)); err != nil {
		return errors.New("remotefetch: invalid pairing response")
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return errors.New("remotefetch: trailing pairing response")
	}
	return nil
}
