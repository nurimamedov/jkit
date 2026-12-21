package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type systemAuthority struct {
	Name          string   `json:"name"`
	Authenticated *bool    `json:"authenticated"`
	Anonymous     *bool    `json:"anonymous"`
	Authorities   []string `json:"authorities"`
}
type systemSID struct {
	Type string `json:"type"`
	SID  string `json:"sid"`
}

func (c *Client) adminSystemPermissions(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	if action == "permissions" {
		if err := p.Only("job", "node"); err != nil {
			return nil, err
		}
		var auth systemAuthority
		if err := c.adminGet(ctx, "/whoAmI/api/json", systemTree("name,authenticated,anonymous,authorities"), &auth); err != nil {
			return nil, err
		}
		if auth.Name == "" || auth.Authenticated == nil || auth.Anonymous == nil {
			return nil, fmt.Errorf("jenkins did not export current identity")
		}
		data := AdminResult{"identity": auth, "effectivePermissionsAvailable": false}
		targets := map[string]string{"overallRead": "/api/json"}
		if p["job"] != "" {
			path, err := adminJobPath(p["job"])
			if err != nil {
				return nil, err
			}
			targets["jobRead"] = path + "/api/json"
		}
		if p["node"] != "" {
			name := p["node"]
			if !adminSystemID.MatchString(name) || strings.TrimSpace(name) != name {
				return nil, fmt.Errorf("invalid node name")
			}
			targets["nodeRead"] = "/computer/" + url.PathEscape(name) + "/api/json"
		}
		probes := map[string]string{}
		for key, path := range targets {
			var metadata struct {
				Class string `json:"_class"`
			}
			err := c.adminGet(ctx, path, systemTree("_class"), &metadata)
			switch {
			case err == nil && metadata.Class != "":
				probes[key] = "allowed"
			case errors.Is(err, ErrAdminDenied):
				probes[key] = "denied"
			case errors.Is(err, ErrAdminNotFound):
				probes[key] = "absent_or_not_visible"
			default:
				probes[key] = "unavailable"
			}
		}
		data["readChecks"] = probes
		return &AdminPlan{Data: data}, nil
	}
	if err := p.Only("type", "role"); err != nil {
		return nil, err
	}
	roleType := p["type"]
	if roleType == "" {
		roleType = "globalRoles"
	}
	switch roleType {
	case "globalRoles", "projectRoles", "slaveRoles":
	default:
		return nil, fmt.Errorf("invalid Role Strategy role type")
	}
	query := url.Values{"type": {roleType}}
	if p["role"] != "" {
		if !adminSystemID.MatchString(p["role"]) {
			return nil, fmt.Errorf("invalid role name")
		}
		query.Set("roleName", p["role"])
		var role struct {
			PermissionIDs map[string]bool `json:"permissionIds"`
			SIDs          []systemSID     `json:"sids"`
		}
		if err := c.adminGet(ctx, "/role-strategy/strategy/getRole", query, &role); err != nil {
			return nil, err
		}
		if role.PermissionIDs == nil {
			return nil, fmt.Errorf("role unavailable or absent")
		}
		return &AdminPlan{Data: AdminResult{"roleType": roleType, "role": p["role"], "permissions": role.PermissionIDs, "assignments": role.SIDs}}, nil
	}
	var roles map[string][]systemSID
	if err := c.adminGet(ctx, "/role-strategy/strategy/getAllRoles", query, &roles); err != nil {
		return nil, err
	}
	if roles == nil {
		return nil, fmt.Errorf("role list unavailable")
	}
	return &AdminPlan{Data: AdminResult{"roleType": roleType, "roles": roles}}, nil
}
