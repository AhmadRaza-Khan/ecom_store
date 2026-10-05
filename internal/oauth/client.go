package oauth

import (
	"context"
	"errors"

	"github.com/ory/fosite"

	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/oauth/oauthdb"
)

// Client is a registered OAuth client.
type Client struct {
	*fosite.DefaultOpenIDConnectClient
	Name                   string
	FirstParty             bool
	RequirePAR             bool
	PostLogoutRedirectURIs []string
}

func clientFromRow(r oauthdb.OauthClient) *Client {
	public := r.ClientType == "public"
	var secret []byte
	authMethod := "none"
	if !public {
		secret = []byte(*r.SecretHash)
		authMethod = "client_secret_basic"
	}
	return &Client{
		DefaultOpenIDConnectClient: &fosite.DefaultOpenIDConnectClient{
			DefaultClient: &fosite.DefaultClient{
				ID: r.ID, Secret: secret, RedirectURIs: r.RedirectUris, GrantTypes: r.GrantTypes,
				ResponseTypes: r.ResponseTypes, Scopes: r.Scopes, Audience: r.Audience, Public: public,
			},
			TokenEndpointAuthMethod: authMethod,
		},
		Name: r.Name, FirstParty: r.FirstParty, RequirePAR: r.RequirePar, PostLogoutRedirectURIs: r.PostLogoutRedirectUris,
	}
}

// secretHasher makes fosite verify client secrets with argon2id.
type secretHasher struct{ h *identity.Hasher }

var errSecretMismatch = errors.New("oauth: client secret mismatch")

func (s secretHasher) Compare(_ context.Context, hash, data []byte) error {
	ok, _, err := s.h.Verify(string(data), string(hash))
	if err != nil {
		return err
	}
	if !ok {
		return errSecretMismatch
	}
	return nil
}

func (s secretHasher) Hash(_ context.Context, data []byte) ([]byte, error) {
	return []byte(s.h.Hash(string(data))), nil
}

// ClientSpec registers or updates a client (first-party clients at boot;
// custom apps via module 30).
type ClientSpec struct {
	ID, Name               string
	Public                 bool
	SecretHash             string
	RedirectURIs           []string
	PostLogoutRedirectURIs []string
	GrantTypes             []string
	Scopes                 []string
	Audience               []string
	FirstParty             bool
	RequirePAR             bool
}

func (s *Server) UpsertClient(ctx context.Context, c ClientSpec) error {
	typ := "confidential"
	var secret *string
	if c.Public {
		typ = "public"
	} else {
		secret = &c.SecretHash
	}
	return oauthdb.New(s.pool).UpsertClient(ctx, oauthdb.UpsertClientParams{
		ID: c.ID, Name: c.Name, ClientType: typ, SecretHash: secret, RedirectUris: c.RedirectURIs,
		PostLogoutRedirectUris: nonNil(c.PostLogoutRedirectURIs), GrantTypes: c.GrantTypes,
		ResponseTypes: []string{"code"}, Scopes: c.Scopes, Audience: nonNil(c.Audience),
		FirstParty: c.FirstParty, RequirePar: c.RequirePAR,
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
