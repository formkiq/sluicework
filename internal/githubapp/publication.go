package githubapp

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"time"
)

// PublicationActor derives the automation identity from this authenticated App,
// rather than allowing a workflow input or an arbitrary configured bot to grant
// unattended dispatch authority. Only the public numeric user ID is cached.
func (c *Client) PublicationActor(ctx context.Context) (int64, error) {
	c.managementMu.Lock()
	cached := c.managementTokens["publication-actor"]
	c.managementMu.Unlock()
	if time.Until(cached.Expires) > time.Minute {
		if id, e := strconv.ParseInt(cached.Value, 10, 64); e == nil && id > 0 {
			return id, nil
		}
	}
	jwt, e := c.jwt(time.Now())
	if e != nil {
		return 0, e
	}
	var app struct {
		ID   int64
		Slug string
	}
	if e = c.request(ctx, "GET", "/app", jwt, nil, &app); e != nil {
		return 0, e
	}
	if app.ID != c.config.AppID || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,99}$`).MatchString(app.Slug) {
		return 0, errors.New("publication App identity differs")
	}
	token, e := c.queueToken(ctx)
	if e != nil {
		return 0, e
	}
	var actor struct {
		ID          int64
		Type, Login string
	}
	if e = c.request(ctx, "GET", "/users/"+url.PathEscape(app.Slug+"[bot]"), token, nil, &actor); e != nil {
		return 0, e
	}
	if actor.ID <= 0 || actor.Type != "Bot" || actor.Login != app.Slug+"[bot]" {
		return 0, errors.New("publication automation account is invalid")
	}
	c.managementMu.Lock()
	if c.managementTokens == nil {
		c.managementTokens = map[string]cachedManagementToken{}
	}
	c.managementTokens["publication-actor"] = cachedManagementToken{Value: strconv.FormatInt(actor.ID, 10), Expires: time.Now().Add(time.Hour)}
	c.managementMu.Unlock()
	return actor.ID, nil
}
