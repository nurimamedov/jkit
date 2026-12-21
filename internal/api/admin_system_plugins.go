package api

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
)

var systemPluginID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type systemPluginDependency struct {
	ShortName string `json:"shortName"`
	Version   string `json:"version"`
	Optional  *bool  `json:"optional"`
}
type systemPlugin struct {
	ShortName           string                   `json:"shortName"`
	Version             string                   `json:"version"`
	Active              *bool                    `json:"active"`
	Enabled             *bool                    `json:"enabled"`
	HasUpdate           *bool                    `json:"hasUpdate"`
	RequiredCoreVersion string                   `json:"requiredCoreVersion"`
	Dependencies        []systemPluginDependency `json:"dependencies"`
}

func (c *Client) adminInstalledPlugins(ctx context.Context) ([]systemPlugin, error) {
	var response struct {
		Plugins []systemPlugin `json:"plugins"`
	}
	if err := c.adminGet(ctx, "/pluginManager/api/json", systemTree("plugins[shortName,version,active,enabled,hasUpdate,requiredCoreVersion,dependencies[shortName,version,optional]]"), &response); err != nil {
		return nil, err
	}
	if response.Plugins == nil {
		return nil, fmt.Errorf("jenkins plugin inventory unavailable")
	}
	return response.Plugins, nil
}

type systemPluginRelease struct {
	Name                   string            `json:"name"`
	SourceID               string            `json:"sourceId"`
	Version                string            `json:"version"`
	RequiredCore           string            `json:"requiredCore"`
	Compatible             *bool             `json:"compatible"`
	CompatibleSinceVersion string            `json:"compatibleSinceVersion"`
	Dependencies           map[string]string `json:"dependencies"`
	NeededDependencies     []struct {
		Name     string `json:"name"`
		Version  string `json:"version"`
		SourceID string `json:"sourceId"`
	} `json:"neededDependencies"`
}
type systemUpdateSite struct {
	ID            string                `json:"id"`
	DataTimestamp int64                 `json:"dataTimestamp"`
	Updates       []systemPluginRelease `json:"updates"`
	Availables    []systemPluginRelease `json:"availables,omitempty"`
}
type systemUpdateJob struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Status *struct {
		Type    string `json:"type"`
		Success *bool  `json:"success"`
	} `json:"status"`
}
type systemUpdateCenter struct {
	Sites                        []systemUpdateSite `json:"sites"`
	Jobs                         []systemUpdateJob  `json:"jobs"`
	RestartRequiredForCompletion *bool              `json:"restartRequiredForCompletion"`
}

func (c *Client) adminUpdateCenter(ctx context.Context, available bool) (*systemUpdateCenter, error) {
	const release = "name,sourceId,version,requiredCore,compatible,compatibleSinceVersion,dependencies,neededDependencies[name,sourceId,version]"
	tree := "sites[id,dataTimestamp,updates[" + release + "]"
	if available {
		tree += ",availables[" + release + "]"
	}
	tree += "],jobs[id,name,type,status[type,success]],restartRequiredForCompletion"
	var response systemUpdateCenter
	if err := c.adminGet(ctx, "/updateCenter/api/json", systemTree(tree), &response); err != nil {
		return nil, err
	}
	if response.Sites == nil {
		return nil, fmt.Errorf("configured update sites unavailable")
	}
	return &response, nil
}

func (c *Client) adminSystemPlugins(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	if action == "plugin-install" {
		if err := p.Only("plugin", "site"); err != nil {
			return nil, err
		}
		if !systemPluginID.MatchString(p["plugin"]) || !systemPluginID.MatchString(p["site"]) {
			return nil, fmt.Errorf("plugin and configured site ID are required")
		}
	} else if err := p.Only(); err != nil {
		return nil, err
	}
	installed, err := c.adminInstalledPlugins(ctx)
	if err != nil {
		return nil, err
	}
	if action == "plugins" {
		return &AdminPlan{Data: AdminResult{"plugins": installed}}, nil
	}
	center, err := c.adminUpdateCenter(ctx, action == "plugin-install")
	if err != nil {
		return nil, err
	}
	if action == "plugin-updates" {
		return &AdminPlan{Data: AdminResult{"sites": center.Sites, "restartRequiredForCompletion": center.RestartRequiredForCompletion, "jobs": center.Jobs}}, nil
	}
	name, site := p["plugin"], p["site"]
	var selected *systemPluginRelease
	var timestamp int64
	for _, s := range center.Sites {
		if s.ID != site {
			continue
		}
		for _, row := range append(s.Updates, s.Availables...) {
			if row.Name == name && row.SourceID == site {
				if selected != nil {
					return nil, fmt.Errorf("ambiguous update-center release")
				}
				release := row
				selected = &release
				timestamp = s.DataTimestamp
			}
		}
	}
	if center.Jobs == nil {
		return nil, fmt.Errorf("update-center job inventory unavailable")
	}
	if selected == nil || timestamp <= 0 || selected.Version == "" || selected.Compatible == nil || !*selected.Compatible || selected.RequiredCore == "" || selected.NeededDependencies == nil || selected.Dependencies == nil {
		return nil, fmt.Errorf("compatible release with complete update-center metadata unavailable")
	}
	if len(selected.NeededDependencies) > 0 {
		return nil, fmt.Errorf("install requires additional plugin changes; review and install dependencies separately")
	}
	byName := make(map[string]systemPlugin, len(installed))
	for _, row := range installed {
		byName[row.ShortName] = row
	}
	dependencies := make([]systemPlugin, 0, len(selected.Dependencies))
	for dep := range selected.Dependencies {
		row, ok := byName[dep]
		if !ok || row.Active == nil || !*row.Active || row.Enabled == nil || !*row.Enabled {
			return nil, fmt.Errorf("required dependency is not already active and enabled")
		}
		dependencies = append(dependencies, row)
	}
	sort.Slice(dependencies, func(i, j int) bool { return dependencies[i].ShortName < dependencies[j].ShortName })
	prior := byName[name]
	var jobIDs []int
	for _, job := range center.Jobs {
		if job.Name == name {
			if job.Status == nil {
				return nil, fmt.Errorf("prior plugin installation state unavailable")
			}
			switch job.Status.Type {
			case "Failure", "Skipped":
			case "Success":
				if center.RestartRequiredForCompletion == nil || *center.RestartRequiredForCompletion {
					return nil, fmt.Errorf("prior plugin installation may require restart")
				}
			default:
				return nil, fmt.Errorf("prior plugin installation may still be in progress")
			}
			jobIDs = append(jobIDs, job.ID)
		}
	}
	sort.Ints(jobIDs)
	return &AdminPlan{Data: AdminResult{"plugin": name, "site": site, "siteDataTimestamp": timestamp, "release": selected, "installedVersion": prior.Version, "dependencies": dependencies, "previousJobs": jobIDs, "dynamicLoad": false},
		Apply: func() (AdminResult, error) {
			// The standard form submits only a plugin and the configured site ID.
			// No dynamicLoad parameter means installation for the next restart.
			status, err := c.adminPost(ctx, "/pluginManager/install", url.Values{"plugin." + name + "." + site: {"on"}})
			if err != nil {
				return nil, err
			}
			result := AdminResult{"httpStatus": status, "state": "needs_reconciliation", "verified": false}
			var after struct {
				Jobs                         []systemUpdateJob `json:"jobs"`
				RestartRequiredForCompletion *bool             `json:"restartRequiredForCompletion"`
			}
			if err := c.adminGet(ctx, "/updateCenter/api/json", systemTree("jobs[id,name,type,status[type,success]],restartRequiredForCompletion"), &after); err == nil {
				seen := map[int]bool{}
				for _, id := range jobIDs {
					seen[id] = true
				}
				newIDs := []int{}
				var newJob *systemUpdateJob
				for _, job := range after.Jobs {
					if job.Name == name && !seen[job.ID] {
						newIDs = append(newIDs, job.ID)
						row := job
						newJob = &row
					}
				}
				result["newJobIds"] = newIDs
				result["restartRequiredForCompletion"] = after.RestartRequiredForCompletion
				if len(newIDs) == 1 {
					result["state"] = "submitted"
					if newJob.Status != nil {
						result["installationStatus"] = newJob.Status.Type
						if newJob.Status.Type == "Failure" {
							result["state"] = "installation_failed"
						}
					}
				}
			}
			return result, nil
		}}, nil
}
