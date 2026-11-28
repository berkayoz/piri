package trust

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"

	"github.com/sigstore/sigstore/pkg/oauthflow"
)

// Sigstore public-good OIDC settings, as cosign uses them.
const (
	defaultOIDCIssuer = "https://oauth2.sigstore.dev/auth"
	defaultClientID   = "sigstore"
	audience          = "sigstore"
)

// IdentityToken finds an OIDC token for keyless signing, in order: the
// explicit token, $SIGSTORE_ID_TOKEN, GitHub Actions' ambient token (the
// workflow needs `permissions: id-token: write`), and, if interactive is
// set, the Sigstore browser flow.
func IdentityToken(ctx context.Context, explicit string, interactive bool) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if t := os.Getenv("SIGSTORE_ID_TOKEN"); t != "" {
		return t, nil
	}
	if u, t := os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN"); u != "" && t != "" {
		return githubActionsToken(ctx, u, t)
	}
	if !interactive {
		return "", fmt.Errorf("keyless signing needs an OIDC identity token: pass --identity-token, set SIGSTORE_ID_TOKEN, run in GitHub Actions with id-token: write, or sign with --key")
	}
	tok, err := oauthflow.OIDConnect(defaultOIDCIssuer, defaultClientID, "", "", oauthflow.DefaultIDTokenGetter)
	if err != nil {
		return "", fmt.Errorf("OIDC login: %v", err)
	}
	return tok.RawString, nil
}

func githubActionsToken(ctx context.Context, reqURL, bearer string) (string, error) {
	u, err := url.Parse(reqURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub Actions OIDC token: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub Actions OIDC token: %s", resp.Status)
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Value == "" {
		return "", fmt.Errorf("GitHub Actions OIDC token: unexpected response")
	}
	return out.Value, nil
}
