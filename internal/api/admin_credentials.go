package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	credentialStringClass = "org.jenkinsci.plugins.plaincredentials.impl.StringCredentialsImpl"
	credentialUserClass   = "com.cloudbees.plugins.credentials.impl.UsernamePasswordCredentialsImpl"
)

var credentialPathName = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{1,256}$`)
var credentialIndexID = regexp.MustCompile(`^index-[0-9]+$`)

func validCredentialName(name string) bool {
	return name != "." && name != ".." && credentialPathName.MatchString(name)
}

type credentialMetadata struct {
	ID          string `json:"id"`
	TypeName    string `json:"typeName"`
	Description string `json:"description"`
}

func (c *Client) credentialList(ctx context.Context, path string) ([]credentialMetadata, error) {
	var response struct {
		Credentials *[]credentialMetadata `json:"credentials"`
	}
	err := c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"credentials[id,typeName,description]"}}, &response)
	if err != nil {
		return nil, err
	}
	if response.Credentials == nil {
		return nil, errors.New("credential list unavailable")
	}
	items := *response.Credentials
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	for i, item := range items {
		if item.ID == "" || item.TypeName == "" || i > 0 && items[i-1].ID == item.ID {
			return nil, errors.New("incomplete credential metadata")
		}
	}
	return items, nil
}

func findCredential(items []credentialMetadata, id string) *credentialMetadata {
	for _, item := range items {
		if item.ID == id {
			return &item
		}
	}
	return nil
}

type credentialRedactedValue struct {
	Placeholder *struct{} `xml:"secret-redacted"`
	Text        string    `xml:",chardata"`
}

type credentialRedactedConfig struct {
	XMLName        xml.Name
	ID             string                       `xml:"id"`
	Scope          string                       `xml:"scope"`
	Description    string                       `xml:"description"`
	Username       string                       `xml:"username"`
	UsernameSecret *bool                        `xml:"usernameSecret"`
	Password       *credentialRedactedValue     `xml:"password"`
	Secret         *credentialRedactedValue     `xml:"secret"`
	Unknown        []struct{ XMLName xml.Name } `xml:",any"`
}

func (c *Client) credentialConfig(ctx context.Context, path, id, store string) (credentialRedactedConfig, error) {
	var cfg credentialRedactedConfig
	if err := c.adminGetXML(ctx, path+"/config.xml", &cfg); err != nil {
		return credentialRedactedConfig{}, err
	}
	if cfg.ID != id || len(cfg.Unknown) != 0 || (cfg.Scope != "GLOBAL" && (store != "system" || cfg.Scope != "SYSTEM")) {
		return credentialRedactedConfig{}, errors.New("unsupported or incomplete credential configuration")
	}
	var value *credentialRedactedValue
	switch cfg.XMLName.Local {
	case credentialStringClass:
		if cfg.Username != "" || cfg.UsernameSecret != nil || cfg.Password != nil {
			return credentialRedactedConfig{}, errors.New("unsupported secret-text configuration")
		}
		value = cfg.Secret
	case credentialUserClass:
		if cfg.Secret != nil || cfg.UsernameSecret == nil || *cfg.UsernameSecret {
			return credentialRedactedConfig{}, errors.New("username secrecy setting unsupported for rotation")
		}
		value = cfg.Password
	default:
		return credentialRedactedConfig{}, errors.New("unsupported credential type")
	}
	if value == nil || value.Placeholder == nil || strings.TrimSpace(value.Text) != "" {
		return credentialRedactedConfig{}, errors.New("credential secret was not redacted by Jenkins")
	}
	// Retain only the public configuration fields used to preserve settings.
	cfg.Secret = nil
	cfg.Password = nil
	return cfg, nil
}

func credentialRevision(cfg credentialRedactedConfig) string {
	data, _ := json.Marshal(cfg)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func credentialBody(cfg credentialRedactedConfig, secret string) ([]byte, error) {
	// encoding/xml silently replaces invalid XML characters. Reject before POST.
	for _, value := range []string{secret, cfg.Username, cfg.Description} {
		if !utf8.ValidString(value) || strings.ContainsFunc(value, func(r rune) bool {
			return r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff
		}) {
			return nil, errors.New("credential input contains unsupported XML characters")
		}
	}
	body := struct {
		XMLName        xml.Name
		Scope          string  `xml:"scope"`
		ID             string  `xml:"id"`
		Description    string  `xml:"description"`
		Username       *string `xml:"username,omitempty"`
		UsernameSecret *bool   `xml:"usernameSecret,omitempty"`
		Password       *string `xml:"password,omitempty"`
		Secret         *string `xml:"secret,omitempty"`
	}{XMLName: cfg.XMLName, Scope: cfg.Scope, ID: cfg.ID, Description: cfg.Description}
	if cfg.XMLName.Local == credentialStringClass {
		body.Secret = &secret
	} else {
		body.Username, body.UsernameSecret, body.Password = &cfg.Username, cfg.UsernameSecret, &secret
	}
	data, err := xml.Marshal(body)
	if err != nil {
		return nil, errors.New("could not encode credential configuration")
	}
	return data, nil
}

func (c *Client) adminCredentials(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	keys := []string{"store", "folder", "domain"}
	switch action {
	case "domains":
		keys = keys[:2]
	case "list":
	case "metadata", "usage", "delete":
		keys = append(keys, "id")
	case "create":
		keys = append(keys, "id", "kind", "scope", "username", "description", "secret")
	case "rotate":
		keys = append(keys, "id", "secret")
	default:
		return nil, errors.New("unknown credentials action")
	}
	if err := p.Only(keys...); err != nil {
		return nil, err
	}
	store := p["store"]
	root := "/credentials/store/system"
	switch store {
	case "system":
		if p["folder"] != "" {
			return nil, errors.New("folder only applies to folder store")
		}
	case "folder":
		path, err := adminJobPath(p["folder"])
		if err != nil {
			return nil, err
		}
		root = path + "/credentials/store/folder"
	default:
		return nil, errors.New("store must be system or folder")
	}
	base := AdminResult{"store": store, "folder": p["folder"]}
	if action == "domains" {
		var response struct {
			Domains map[string]struct {
				URLName string `json:"urlName"`
			} `json:"domains"`
		}
		if err := c.adminGet(ctx, root+"/api/json", url.Values{"tree": {"domains[urlName]"}}, &response); err != nil {
			return nil, err
		}
		if response.Domains == nil {
			return nil, errors.New("domain list unavailable")
		}
		domains := make([]string, 0, len(response.Domains))
		for _, domain := range response.Domains {
			if domain.URLName == "" {
				return nil, errors.New("incomplete domain metadata")
			}
			domains = append(domains, domain.URLName)
		}
		sort.Strings(domains)
		base["domains"] = domains
		return &AdminPlan{Data: base}, nil
	}
	domain := p["domain"]
	if domain == "" {
		domain = "_"
	}
	if !validCredentialName(domain) {
		return nil, errors.New("invalid credential domain name")
	}
	base["domain"] = domain
	path := root + "/domain/" + url.PathEscape(domain)
	id := p["id"]
	if action != "list" && !validCredentialName(id) {
		return nil, errors.New("invalid credential ID")
	}
	if (action == "create" || action == "rotate" || action == "delete") && credentialIndexID.MatchString(id) {
		return nil, errors.New("synthetic credential IDs cannot be mutated")
	}
	items, err := c.credentialList(ctx, path)
	if err != nil {
		return nil, err
	}
	if action == "list" {
		base["items"] = items
		return &AdminPlan{Data: base}, nil
	}
	base["id"] = id
	credential := findCredential(items, id)
	if action == "create" {
		if credential != nil {
			return nil, errors.New("credential ID already exists in selected domain")
		}
	} else if credential == nil {
		return nil, ErrAdminNotFound
	}
	entryPath := path + "/credential/" + url.PathEscape(id)
	if action == "metadata" {
		base["metadata"] = credential
		return &AdminPlan{Data: base}, nil
	}
	if action == "usage" {
		var response struct {
			ID          string `json:"id"`
			Fingerprint *struct {
				Usage *[]struct {
					Name string `json:"name"`
				} `json:"usage"`
			} `json:"fingerprint"`
		}
		if err := c.adminGet(ctx, entryPath+"/api/json", url.Values{"tree": {"id,fingerprint[usage[name]]"}}, &response); err != nil {
			return nil, err
		}
		if response.ID != id {
			return nil, errors.New("credential identity mismatch")
		}
		base["complete"] = false
		base["source"] = "credentials-plugin-fingerprint"
		base["trackingAvailable"] = response.Fingerprint != nil && response.Fingerprint.Usage != nil
		jobs := make([]string, 0)
		if response.Fingerprint != nil && response.Fingerprint.Usage != nil {
			for _, usage := range *response.Fingerprint.Usage {
				if usage.Name != "" {
					jobs = append(jobs, usage.Name)
				}
			}
		}
		sort.Strings(jobs)
		base["jobs"] = jobs
		return &AdminPlan{Data: base}, nil
	}
	base["before"] = credential
	var cfg credentialRedactedConfig
	var body []byte
	if action == "create" || action == "rotate" {
		if p["secret"] == "" {
			return nil, errors.New("secret required via standard input")
		}
		if action == "rotate" {
			cfg, err = c.credentialConfig(ctx, entryPath, id, store)
			if err != nil {
				return nil, err
			}
			base["metadataRevision"] = credentialRevision(cfg)
		} else {
			cfg = credentialRedactedConfig{ID: id, Scope: p["scope"], Description: p["description"], Username: p["username"]}
			if cfg.Scope == "" {
				cfg.Scope = "GLOBAL"
			}
			if cfg.Scope != "GLOBAL" && (store != "system" || cfg.Scope != "SYSTEM") {
				return nil, errors.New("unsupported credential scope for selected store")
			}
			switch p["kind"] {
			case "secret-text":
				if _, exists := p["username"]; exists {
					return nil, errors.New("username only applies to username-password")
				}
				cfg.XMLName.Local = credentialStringClass
			case "username-password":
				if cfg.Username == "" {
					return nil, errors.New("username required for username-password")
				}
				cfg.XMLName.Local = credentialUserClass
				publicUsername := false
				cfg.UsernameSecret = &publicUsername
			default:
				return nil, errors.New("kind must be secret-text or username-password")
			}
		}
		base["kind"] = cfg.XMLName.Local
		base["scope"] = cfg.Scope
		base["expectedMetadataRevision"] = credentialRevision(cfg)
		body, err = credentialBody(cfg, p["secret"])
		if err != nil {
			return nil, err
		}
	}
	return &AdminPlan{Data: base, Apply: func() (AdminResult, error) {
		receipt := AdminResult{"store": store, "folder": p["folder"], "domain": domain, "id": id, "action": action, "state": "needs_reconciliation", "metadataVerified": false}
		method, endpoint := http.MethodPost, entryPath+"/config.xml"
		if action == "delete" {
			method = http.MethodDelete
		} else {
			receipt["secretVerified"] = false
			if action == "create" {
				endpoint = path + "/createCredentials"
			}
		}
		status, err := c.adminXML(ctx, endpoint, method, body)
		if err != nil || status != http.StatusOK {
			if errors.Is(err, ErrAdminDenied) || errors.Is(err, ErrAdminNotFound) {
				return nil, err
			}
			if status == http.StatusConflict {
				return nil, errors.New("credential mutation rejected (HTTP 409)")
			}
			receipt["httpStatus"] = status
			return receipt, nil
		}
		receipt["httpStatus"] = status
		if action == "delete" {
			after, err := c.credentialList(ctx, path)
			if err == nil && findCredential(after, id) == nil {
				receipt["state"] = "verified"
				receipt["metadataVerified"] = true
			}
		} else {
			after, err := c.credentialConfig(ctx, entryPath, id, store)
			if err == nil && credentialRevision(after) == credentialRevision(cfg) {
				receipt["state"] = "accepted"
				receipt["metadataVerified"] = true
			}
		}
		return receipt, nil
	}}, nil
}
