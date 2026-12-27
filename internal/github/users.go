package github

import (
	"context"
	"fmt"
	"strings"
)

// Account is a GitHub account.
type Account struct {
	Login string
	ID    int64
	// Person reports whether it is a user account, not that of an app or bot.
	// Accounts that people made for automation look like any other user.
	Person bool
}

// GetAccount looks up an account by name. Some apps have a name that the API
// doesn't know. They are returned without an ID.
func (c *Client) GetAccount(ctx context.Context, login string) (Account, error) {
	if login == "" || strings.ContainsAny(login, "/?#%") {
		return Account{}, fmt.Errorf("invalid account name %q", login)
	}
	user, _, err := c.client.Users.Get(ctx, login)
	if IsNotFound(err) {
		return Account{Login: login}, nil
	}
	if err != nil {
		return Account{}, fmt.Errorf("failed to look up account %s: %w", login, err)
	}
	return Account{Login: login, ID: user.GetID(), Person: user.GetType() == "User" && !strings.HasSuffix(login, "[bot]")}, nil
}
