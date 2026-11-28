package githubapp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ValidAccountType includes an empty legacy mode; new connections select auto.
func ValidAccountType(kind string) bool {
	return kind == "" || kind == "auto" || kind == "personal" || kind == "organization"
}

type Account struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

func (b *Broker) Account(ctx context.Context) (Account, error) {
	if source, ok := b.client.(interface {
		Account(context.Context) (Account, error)
	}); ok {
		return source.Account(ctx)
	}
	return Account{}, errors.New("GitHub account detection is unavailable")
}

// Account verifies the installation owner, rather than trusting a username or
// treating a failed organization API request as proof of a personal account.
func (c *Client) Account(ctx context.Context) (Account, error) {
	c.accountMu.Lock()
	defer c.accountMu.Unlock()
	if c.account != nil {
		return *c.account, nil
	}
	jwt, err := c.jwt(time.Now())
	if err != nil {
		return Account{}, err
	}
	var result struct {
		Account struct{ Login, Type string } `json:"account"`
	}
	if err = c.request(ctx, "GET", fmt.Sprintf("/app/installations/%d", c.config.InstallationID), jwt, nil, &result); err != nil {
		return Account{}, err
	}
	kind := map[string]string{"User": "personal", "Organization": "organization"}[result.Account.Type]
	if kind == "" || !strings.EqualFold(result.Account.Login, strings.Split(c.config.Repository, "/")[0]) {
		return Account{}, errors.New("GitHub installation owner differs from the configured repository")
	}
	if c.config.AccountType != "" && c.config.AccountType != "auto" && c.config.AccountType != kind {
		return Account{}, errors.New("GitHub installation account type differs from the selected account type")
	}
	a := Account{Login: result.Account.Login, Type: kind}
	c.account = &a
	return a, nil
}

func (c *Client) organizationAccess(ctx context.Context) (bool, error) {
	if !c.config.OrganizationRunners || c.config.AccountType == "personal" {
		return false, nil
	}
	if c.config.AccountType == "auto" {
		a, err := c.Account(ctx)
		return a.Type == "organization", err
	}
	return true, nil
}

// RepositoryCapabilityLabel advertises only the owner's explicitly approved
// sharing scope. It is withdrawn with routing labels on pause or drain.
func RepositoryCapabilityLabel(repository string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(repository)))
	return fmt.Sprintf("sluicework-repo-%x", sum[:12])
}

func (c *Client) CheckPersonalRepository(ctx context.Context) error {
	a, err := c.Account(ctx)
	if err != nil {
		return err
	}
	if a.Type != "personal" {
		return errors.New("repository sharing without a runner group requires a personal account")
	}
	token, err := c.installationToken(ctx, true)
	if err != nil {
		return err
	}
	var repo struct {
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	}
	if err = c.request(ctx, "GET", "/repos/"+c.config.Repository, token, nil, &repo); err != nil {
		return err
	}
	if !repo.Private || !strings.EqualFold(repo.FullName, c.config.Repository) {
		return errors.New("personal shared runners require explicitly approved private repositories")
	}
	return nil
}
