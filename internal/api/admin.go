package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// AdminRequest is read exclusively from stdin. Never log or persist it.
type AdminRequest map[string]string
type AdminResult map[string]any
type AdminPlan struct {
	Data  AdminResult
	Apply func() (AdminResult, error)
}

var ErrAdminNotFound = errors.New("jenkins resource absent or not visible")
var ErrAdminDenied = errors.New("jenkins authorization required")

func (p AdminRequest) Only(keys ...string) error {
	for k := range p {
		ok := false
		for _, allowed := range keys {
			if k == allowed {
				ok = true
				break
			}
		}
		if !ok {
			return errors.New("unexpected input field")
		}
	}
	return nil
}

func adminJobPath(job string) (string, error) {
	if ValidateConfigJob(job) != nil || job != "ALPHA" && job != "BETA" && !strings.HasPrefix(job, "ALPHA/") && !strings.HasPrefix(job, "BETA/") {
		return "", errors.New("expected canonical ALPHA or BETA path")
	}
	return NormalizeJobPath(job), nil
}

func adminHTTPError(code int) error {
	switch code {
	case 401, 403:
		return ErrAdminDenied
	case 404:
		return ErrAdminNotFound
	}
	return fmt.Errorf("unexpected Jenkins status %d", code)
}

func (c *Client) adminRead(ctx context.Context, path string, query url.Values) ([]byte, error) {
	scoped, err := c.configClient()
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scoped.host+path, nil)
	if err != nil {
		return nil, errors.New("invalid Jenkins endpoint")
	}
	resp, err := scoped.httpClient.Do(req)
	if err != nil {
		return nil, errors.New("jenkins read failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return nil, adminHTTPError(resp.StatusCode)
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("jenkins response incomplete or above 4 MiB")
	}
	return data, nil
}
func (c *Client) adminGet(ctx context.Context, path string, query url.Values, dst any) error {
	data, err := c.adminRead(ctx, path, query)
	if err != nil {
		return err
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) || json.Unmarshal(data, dst) != nil {
		return errors.New("invalid JSON response")
	}
	return nil
}
func (c *Client) adminGetXML(ctx context.Context, path string, dst any) error {
	data, err := c.adminRead(ctx, path, nil)
	if err != nil {
		return err
	}
	if ValidateConfigXML(data) != nil || configXMLDecoder(data).Decode(dst) != nil {
		return errors.New("invalid metadata XML")
	}
	return nil
}

func (c *Client) adminXML(ctx context.Context, path, method string, body []byte) (int, error) {
	if method != http.MethodPost && method != http.MethodDelete {
		return 0, errors.New("unsupported XML method")
	}
	return c.adminSend(ctx, path, method, "application/xml; charset=UTF-8", body)
}
func (c *Client) adminPost(ctx context.Context, path string, form url.Values) (int, error) {
	return c.adminSend(ctx, path, http.MethodPost, "application/x-www-form-urlencoded", []byte(form.Encode()))
}
func (c *Client) adminSend(ctx context.Context, path, method, content string, body []byte) (int, error) {
	scoped, err := c.configClient()
	if err != nil {
		return 0, err
	}
	crumb, err := scoped.crumbs.ensureCrumbContext(ctx)
	if err != nil {
		return 0, errors.New("cannot obtain Jenkins crumb")
	}
	req, err := http.NewRequestWithContext(ctx, method, scoped.host+path, io.NopCloser(bytes.NewReader(body)))
	if err != nil {
		return 0, errors.New("invalid Jenkins endpoint")
	}
	// Supply an exact length without making the body replayable.
	if len(body) == 0 {
		req.Body = http.NoBody
	} else {
		req.ContentLength = int64(len(body))
	}
	req.Header.Set("Content-Type", content)
	if crumb != nil {
		req.Header.Set(crumb.CrumbRequestField, crumb.Crumb)
	}
	resp, err := scoped.httpClient.Do(req)
	if err != nil {
		return 0, errors.New("jenkins response lost; verify before retrying")
	}
	defer func() { _ = resp.Body.Close() }()
	status := resp.StatusCode
	if status == 302 || status == 303 {
		loc, e := resp.Location()
		if e == nil && originForURL(req.URL).allows(loc) && !strings.Contains(strings.ToLower(loc.Path), "/login") {
			return status, nil
		}
	}
	if status < 200 || status >= 300 {
		return status, adminHTTPError(status)
	}
	return status, nil
}

// PrepareAdmin binds approval to the authenticated principal, host, full input
// and read-only preflight. A keyed digest avoids publishing password verifiers.
func (c *Client) PrepareAdmin(ctx context.Context, domain, action string, p AdminRequest) (*AdminPlan, string, error) {
	u, err := url.Parse(c.host)
	if err != nil || originForURL(u).host == "" || (u.Scheme != "https" && !net.ParseIP(u.Hostname()).IsLoopback() && u.Hostname() != "localhost") {
		return nil, "", errors.New("administration requires HTTPS or loopback")
	}
	scoped, err := c.configClient()
	if err != nil {
		return nil, "", err
	}
	var plan *AdminPlan
	switch domain {
	case "credentials":
		plan, err = scoped.adminCredentials(ctx, action, p)
	case "jobs":
		plan, err = scoped.adminJobs(ctx, action, p)
	case "system":
		plan, err = scoped.adminSystem(ctx, action, p)
	case "archives":
		plan, err = scoped.adminArchives(ctx, action, p)
	case "evidence":
		plan, err = scoped.adminEvidence(ctx, action, p)
	case "pipeline":
		plan, err = scoped.adminPipeline(ctx, action, p)
	default:
		return nil, "", errors.New("unknown administration domain")
	}
	if err != nil {
		return nil, "", err
	}
	if plan == nil || plan.Data == nil {
		return nil, "", errors.New("missing administration evidence")
	}
	if plan.Apply == nil {
		return plan, "", nil
	}
	if c.token == "" {
		return nil, "", ErrAdminDenied
	}
	mac := hmac.New(sha256.New, []byte(c.token))
	if err = json.NewEncoder(mac).Encode([]any{"jkit-admin-v1", c.host, c.user, domain, action, p, plan.Data}); err != nil {
		return nil, "", errors.New("unable to bind plan")
	}
	return plan, hex.EncodeToString(mac.Sum(nil)), nil
}
