package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	appctx "github.com/ysmaoui/jkit/internal/context"
)

var adminSystemID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. -]{0,127}$`)

func systemTree(tree string) url.Values { return url.Values{"tree": {tree}} }

type systemLabel struct {
	Name string `json:"name"`
}

type systemExecutor struct {
	Number      int    `json:"number"`
	Idle        *bool  `json:"idle"`
	LikelyStuck *bool  `json:"likelyStuck"`
	Progress    *int   `json:"progress"`
	Job         string `json:"job,omitempty"`
	Build       int    `json:"build,omitempty"`
	Executable  *struct {
		URL string `json:"url"`
	} `json:"currentExecutable,omitempty"`
}

type systemMonitor struct {
	Size                    *int64 `json:"size,omitempty"`
	AvailablePhysicalMemory *int64 `json:"availablePhysicalMemory,omitempty"`
	TotalPhysicalMemory     *int64 `json:"totalPhysicalMemory,omitempty"`
	AvailableSwapSpace      *int64 `json:"availableSwapSpace,omitempty"`
	TotalSwapSpace          *int64 `json:"totalSwapSpace,omitempty"`
	Diff                    *int64 `json:"diff,omitempty"`
}

type systemNode struct {
	DisplayName         string           `json:"displayName"`
	Offline             *bool            `json:"offline"`
	TemporarilyOffline  *bool            `json:"temporarilyOffline"`
	LaunchSupported     *bool            `json:"launchSupported"`
	ManualLaunchAllowed *bool            `json:"manualLaunchAllowed"`
	Idle                *bool            `json:"idle"`
	NumExecutors        *int             `json:"numExecutors"`
	AssignedLabels      []systemLabel    `json:"assignedLabels"`
	Executors           []systemExecutor `json:"executors"`
	OneOffExecutors     []systemExecutor `json:"oneOffExecutors"`
	MonitorData         systemMonitors   `json:"monitorData"`
}

const systemNodeTree = "displayName,offline,temporarilyOffline,launchSupported,manualLaunchAllowed,idle,numExecutors,assignedLabels[name],executors[number,idle,likelyStuck,progress,currentExecutable[url]],oneOffExecutors[number,idle,likelyStuck,progress,currentExecutable[url]],monitorData[*]"

type systemMonitors map[string]*systemMonitor

func (m *systemMonitors) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = make(systemMonitors)
	for name, body := range raw {
		switch name {
		case "hudson.node_monitors.DiskSpaceMonitor", "hudson.node_monitors.TemporarySpaceMonitor", "hudson.node_monitors.SwapSpaceMonitor", "hudson.node_monitors.ClockMonitor", "hudson.node_monitors.ResponseTimeMonitor":
			var monitor systemMonitor
			if json.Unmarshal(body, &monitor) == nil {
				(*m)[name] = &monitor
			}
		}
	}
	return nil
}

// Only a same-origin ALPHA/BETA build identity enters the projection.
func (c *Client) systemBuildIdentity(raw string) (string, int) {
	base, err := url.Parse(c.host)
	u, uerr := url.Parse(raw)
	if err != nil || uerr != nil || !originForURL(base).allows(u) {
		return "", 0
	}
	parsed, err := appctx.ParseJenkinsURLUnder(raw, []string{c.host})
	if err != nil || parsed.Host != c.host {
		return "", 0
	}
	if _, err := adminJobPath(parsed.JobPath); err != nil {
		return "", 0
	}
	return parsed.JobPath, parsed.BuildNumber
}

func (c *Client) projectExecutors(executors []systemExecutor) {
	for i := range executors {
		row := &executors[i]
		if row.Executable != nil {
			job, build := c.systemBuildIdentity(row.Executable.URL)
			if build > 0 {
				row.Job, row.Build = job, build
			}
			row.Executable = nil
		}
	}
}

type systemNodes struct {
	Computer       []systemNode `json:"computer"`
	TotalExecutors *int         `json:"totalExecutors"`
	BusyExecutors  *int         `json:"busyExecutors"`
}

func (c *Client) adminNodes(ctx context.Context) (*systemNodes, error) {
	var nodes systemNodes
	if err := c.adminGet(ctx, "/computer/api/json", systemTree("totalExecutors,busyExecutors,computer["+systemNodeTree+"]"), &nodes); err != nil {
		return nil, err
	}
	if nodes.Computer == nil {
		return nil, fmt.Errorf("jenkins did not export computer inventory")
	}
	for i := range nodes.Computer {
		c.projectExecutors(nodes.Computer[i].Executors)
		c.projectExecutors(nodes.Computer[i].OneOffExecutors)
	}
	return &nodes, nil
}

func (c *Client) adminNodeRead(ctx context.Context, path string, name string) (*systemNode, error) {
	var n systemNode
	if err := c.adminGet(ctx, path+"/api/json", systemTree(systemNodeTree), &n); err != nil {
		return nil, err
	}
	if n.Offline == nil || n.TemporarilyOffline == nil || (name != "(built-in)" && name != "(master)" && n.DisplayName != name) {
		return nil, fmt.Errorf("jenkins node identity or state unavailable")
	}
	c.projectExecutors(n.Executors)
	c.projectExecutors(n.OneOffExecutors)
	return &n, nil
}

func (c *Client) adminNodeAction(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	if err := p.Only("node"); err != nil {
		return nil, err
	}
	name := p["node"]
	controller := name == "(built-in)" || name == "(master)" || strings.EqualFold(name, "Built-In Node") || strings.EqualFold(name, "master")
	if !adminSystemID.MatchString(name) && name != "(built-in)" && name != "(master)" || strings.TrimSpace(name) != name {
		return nil, fmt.Errorf("invalid node name")
	}
	if action != "node" && controller {
		return nil, fmt.Errorf("controller node changes are unavailable")
	}
	path := "/computer/" + url.PathEscape(name)
	n, err := c.adminNodeRead(ctx, path, name)
	if err != nil {
		return nil, err
	}
	if action == "node" {
		return &AdminPlan{Data: AdminResult{"node": n}}, nil
	}
	var endpoint string
	switch action {
	case "node-offline":
		if *n.TemporarilyOffline {
			return nil, fmt.Errorf("node already marked temporarily offline")
		}
		endpoint = "/changeOfflineCause"
	case "node-online":
		if !*n.TemporarilyOffline {
			return nil, fmt.Errorf("node is not marked temporarily offline")
		}
		endpoint = "/toggleOffline"
	case "node-connect":
		if !*n.Offline || *n.TemporarilyOffline || n.LaunchSupported == nil || !*n.LaunchSupported || n.ManualLaunchAllowed == nil || !*n.ManualLaunchAllowed {
			return nil, fmt.Errorf("node cannot be launched in its current state")
		}
		endpoint = "/launchSlaveAgent"
	}
	labels := make([]string, 0, len(n.AssignedLabels))
	for _, l := range n.AssignedLabels {
		labels = append(labels, l.Name)
	}
	sort.Strings(labels)
	return &AdminPlan{
		Data: AdminResult{"node": name, "offline": *n.Offline, "temporarilyOffline": *n.TemporarilyOffline, "labels": labels, "numExecutors": n.NumExecutors, "launchSupported": n.LaunchSupported, "manualLaunchAllowed": n.ManualLaunchAllowed},
		Apply: func() (AdminResult, error) {
			current, err := c.adminNodeRead(ctx, path, name)
			if err != nil {
				return nil, err
			}
			if *current.Offline != *n.Offline || *current.TemporarilyOffline != *n.TemporarilyOffline {
				return nil, fmt.Errorf("node state changed before submission")
			}
			form := url.Values{}
			if action == "node-offline" {
				form.Set("offlineMessage", "Maintenance")
			}
			status, err := c.adminPost(ctx, path+endpoint, form)
			if err != nil {
				return nil, err
			}
			result := AdminResult{"httpStatus": status, "node": name, "verified": false, "state": "submitted"}
			actual, err := c.adminNodeRead(ctx, path, name)
			if err != nil {
				result["state"] = "needs_reconciliation"
				return result, nil
			}
			result["offline"] = *actual.Offline
			result["temporarilyOffline"] = *actual.TemporarilyOffline
			verified := (action == "node-offline" && *actual.TemporarilyOffline) ||
				(action == "node-online" && !*actual.TemporarilyOffline) ||
				(action == "node-connect" && !*actual.Offline)
			result["verified"] = verified
			if verified {
				result["state"] = "verified"
			} else {
				result["state"] = "needs_reconciliation"
			}
			return result, nil
		},
	}, nil
}

type systemQueueItem struct {
	ID           int64  `json:"id"`
	Blocked      *bool  `json:"blocked"`
	Buildable    *bool  `json:"buildable"`
	Stuck        *bool  `json:"stuck"`
	InQueueSince *int64 `json:"inQueueSince"`
	Reason       string `json:"reason"`
	Job          string `json:"job,omitempty"`
}

// Queue reasons are plugin-defined free text and can contain parameters or credentials.
// Return recognized resource/scheduling categories, independent of the queue status bits.
func systemQueueReason(reason string) string {
	lower := strings.ToLower(reason)
	switch {
	case strings.Contains(lower, "quieting down"), strings.Contains(lower, "shutting down"):
		return "controller_quieting_down"
	case strings.Contains(lower, "offline"):
		return "node_offline"
	case strings.Contains(lower, "label"):
		return "label_constraint"
	case strings.Contains(lower, "executor"):
		return "executor_wait"
	case strings.Contains(lower, "throttle"):
		return "throttled"
	case strings.Contains(lower, "lock"):
		return "resource_lock"
	case strings.Contains(lower, "already in progress"), strings.Contains(lower, "already running"):
		return "concurrency"
	case reason == "":
		return "unreported"
	default:
		return "other"
	}
}

func (c *Client) adminQueue(ctx context.Context) ([]systemQueueItem, error) {
	var q struct {
		Items []struct {
			systemQueueItem
			Why  string `json:"why"`
			Task struct {
				URL string `json:"url"`
			} `json:"task"`
		} `json:"items"`
	}
	if err := c.adminGet(ctx, "/queue/api/json", systemTree("items[id,why,blocked,buildable,stuck,inQueueSince,task[url]]"), &q); err != nil {
		return nil, err
	}
	if q.Items == nil {
		return nil, fmt.Errorf("jenkins did not export queue inventory")
	}
	items := make([]systemQueueItem, 0, len(q.Items))
	for _, row := range q.Items {
		row.Reason = systemQueueReason(row.Why)
		row.Job, _ = c.systemBuildIdentity(row.Task.URL)
		items = append(items, row.systemQueueItem)
	}
	return items, nil
}

func (c *Client) adminQuietingDown(ctx context.Context) (*bool, error) {
	var health struct {
		QuietingDown *bool `json:"quietingDown"`
	}
	if err := c.adminGet(ctx, "/api/json", systemTree("quietingDown"), &health); err != nil {
		return nil, err
	}
	if health.QuietingDown == nil {
		return nil, fmt.Errorf("jenkins quiet-down state unavailable")
	}
	return health.QuietingDown, nil
}

func (c *Client) adminSystem(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	switch action {
	case "node", "node-offline", "node-online", "node-connect":
		return c.adminNodeAction(ctx, action, p)
	case "plugins", "plugin-updates", "plugin-install":
		return c.adminSystemPlugins(ctx, action, p)
	case "permissions", "roles":
		return c.adminSystemPermissions(ctx, action, p)
	case "libraries", "library-default-version":
		return c.adminSystemLibraries(ctx, action, p)
	}
	if err := p.Only(); err != nil {
		return nil, err
	}
	switch action {
	case "nodes":
		nodes, err := c.adminNodes(ctx)
		if err != nil {
			return nil, err
		}
		return &AdminPlan{Data: AdminResult{"nodes": nodes}}, nil
	case "queue":
		q, err := c.adminQueue(ctx)
		if err != nil {
			return nil, err
		}
		return &AdminPlan{Data: AdminResult{"items": q}}, nil
	case "health":
		quiet, err := c.adminQuietingDown(ctx)
		if err != nil {
			return nil, err
		}
		data := AdminResult{"quietingDown": *quiet, "available": true}
		nodes, err := c.adminNodes(ctx)
		if err == nil {
			data["nodes"] = nodes
		} else {
			data["nodesAvailability"] = "unavailable"
		}
		q, err := c.adminQueue(ctx)
		if err == nil {
			data["queue"] = q
		} else {
			data["queueAvailability"] = "unavailable"
		}
		return &AdminPlan{Data: data}, nil
	case "quiet-down", "cancel-quiet-down":
		quiet, err := c.adminQuietingDown(ctx)
		if err != nil {
			return nil, err
		}
		want := action == "quiet-down"
		if *quiet == want {
			return nil, fmt.Errorf("controller already in requested quiet-down state")
		}
		endpoint := "/cancelQuietDown"
		if want {
			endpoint = "/quietDown"
		}
		return &AdminPlan{Data: AdminResult{"quietingDown": *quiet, "desiredQuietingDown": want},
			Apply: func() (AdminResult, error) {
				current, err := c.adminQuietingDown(ctx)
				if err != nil {
					return nil, err
				}
				if *current != *quiet {
					return nil, fmt.Errorf("controller state changed before submission")
				}
				status, err := c.adminPost(ctx, endpoint, nil)
				if err != nil {
					return nil, err
				}
				result := AdminResult{"httpStatus": status, "verified": false, "state": "needs_reconciliation"}
				actual, err := c.adminQuietingDown(ctx)
				if err == nil {
					result["quietingDown"] = *actual
					if *actual == want {
						result["verified"] = true
						result["state"] = "verified"
					}
				}
				return result, nil
			}}, nil
	case "script-approvals":
		return c.adminSystemScriptApprovals(ctx)
	default:
		return nil, fmt.Errorf("unknown system action")
	}
}
