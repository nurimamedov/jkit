package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/ysmaoui/jkit/internal/jenkins"
	"github.com/ysmaoui/jkit/internal/output"
)

var errPipeline = errors.New("invalid or unavailable pipeline operation")

func adminPositive(s string) (int, error) {
	n, e := strconv.Atoi(s)
	if e != nil || n < 1 || strconv.Itoa(n) != s {
		return 0, errPipeline
	}
	return n, nil
}
func (c *Client) adminPipeline(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	if action == "lint" {
		if p.Only("script") != nil || p["script"] == "" {
			return nil, errPipeline
		}
		resp, e := c.postOnceResponseContext(ctx, "/pipeline-model-converter/validate", strings.NewReader(url.Values{"jenkinsfile": {p["script"]}}.Encode()), "application/x-www-form-urlencoded")
		if e != nil {
			return nil, errPipeline
		}
		defer func() { _ = resp.Body.Close() }()
		data, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
		if resp.StatusCode != 200 || len(data) > 65536 || e != nil {
			return nil, errPipeline
		}
		// Compiler errors may quote the source, including sensitive literals.
		valid := strings.HasPrefix(strings.TrimSpace(string(data)), "Jenkinsfile successfully validated")
		return &AdminPlan{Data: AdminResult{"valid": valid, "declarativeOnly": true}}, nil
	}
	job := p["job"]
	path, e := adminJobPath(job)
	if e != nil {
		return nil, e
	}
	plan := &AdminPlan{Data: AdminResult{"job": job}}
	switch action {
	case "list", "search":
		if p.Only("job", "query") != nil || (action == "search") != (p["query"] != "") {
			return nil, errPipeline
		}
		items := []AdminResult{}
		folders := []string{job}
		visited := 0
		for len(folders) > 0 && visited < 64 && len(items) < 1000 {
			parent := folders[0]
			folders = folders[1:]
			visited++
			base, e := adminJobPath(parent)
			if e != nil {
				return nil, e
			}
			var response struct{ Jobs []jenkins.Job }
			if e = c.adminGet(ctx, base+"/api/json", url.Values{"tree": {"jobs[name,_class,color,inQueue]"}}, &response); e != nil {
				return nil, e
			}
			if response.Jobs == nil {
				return nil, errPipeline
			}
			for _, j := range response.Jobs {
				if len(items) == 1000 {
					plan.Data["truncated"] = true
					break
				}
				if j.Name == "" || strings.Contains(j.Name, "/") {
					return nil, errPipeline
				}
				full := parent + "/" + j.Name
				if action == "search" && (j.IsFolder() || j.IsBranchSource()) {
					folders = append(folders, full)
				}
				if strings.Contains(strings.ToLower(full), strings.ToLower(p["query"])) {
					items = append(items, AdminResult{"job": full, "class": j.Class, "color": j.Color, "inQueue": j.InQueue})
				}
			}
		}
		plan.Data["items"] = items
		plan.Data["remainingFolders"] = len(folders)
		return plan, nil
	case "params":
		if p.Only("job") != nil {
			return nil, errPipeline
		}
		defs, e := c.GetJobParameters(job)
		if e != nil {
			return nil, e
		}
		items := []AdminResult{}
		for _, d := range defs {
			item := AdminResult{"name": d.Name, "type": d.Kind()}
			if d.Default != nil && !d.IsSecret() && !output.IsSecretKey(d.Name) && !output.IsSecretKey(d.Class) {
				item["default"] = output.RedactURLCredentials(output.SanitizeLog(d.DefaultString()))
			}
			items = append(items, item)
		}
		plan.Data["parameters"] = items
		return plan, nil
	}
	if !strings.Contains(job, "/") {
		return nil, errPipeline
	}
	switch action {
	case "enable", "disable", "index", "scan":
		if p.Only("job") != nil {
			return nil, errPipeline
		}
		var meta struct {
			Class    string `json:"_class"`
			Disabled *bool
			FullName string
		}
		if e = c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"_class,disabled,fullName"}}, &meta); e != nil {
			return nil, e
		}
		if meta.FullName != job || meta.Class == "" {
			return nil, errPipeline
		}
		plan.Data["class"] = meta.Class
		kind := jenkins.Job{Class: meta.Class}
		if action == "scan" || action == "index" {
			if !kind.IsBranchSource() {
				return nil, errPipeline
			}
			if action == "scan" {
				suffix := "/indexing/consoleText"
				if kind.IsOrgFolder() {
					suffix = "/computation/consoleText"
				}
				b, e := c.adminRead(ctx, path+suffix, nil)
				if e != nil {
					return nil, e
				}
				log := jenkins.ParseScanLog(string(b))
				items := []AdminResult{}
				for _, h := range log.Heads {
					items = append(items, AdminResult{"name": h.Name, "kind": h.Kind, "criteria": h.Criteria})
				}
				plan.Data["heads"] = items
				plan.Data["bestEffort"] = true
				plan.Data["finished"] = log.Finished
				plan.Data["result"] = log.Result
				return plan, nil
			}
			plan.Apply = func() (AdminResult, error) {
				code, e := c.adminPost(ctx, path+"/build", nil)
				if e != nil || code < 200 || code >= 300 {
					return nil, errPipeline
				}
				return AdminResult{"state": "accepted", "indexing": true}, nil
			}
			return plan, nil
		}
		if meta.Disabled == nil || *meta.Disabled == (action == "disable") {
			return nil, errPipeline
		}
		plan.Data["disabled"] = *meta.Disabled
		plan.Apply = func() (AdminResult, error) {
			if _, e := c.adminPost(ctx, path+"/"+action, nil); e != nil {
				return nil, e
			}
			state, e := c.GetJobEnablement(job)
			if e != nil || !state.Supported || state.Disabled != (action == "disable") {
				return nil, errPipeline
			}
			return AdminResult{"state": "verified", "disabled": state.Disabled}, nil
		}
		return plan, nil
	case "cancel":
		if p.Only("job", "id") != nil {
			return nil, errPipeline
		}
		id, e := adminPositive(p["id"])
		if e != nil {
			return nil, e
		}
		var q jenkins.QueueItem
		route := "/queue/item/" + p["id"] + "/api/json"
		if e = c.adminGet(ctx, route, url.Values{"tree": {"id,task[url],cancelled,executable[number]"}}, &q); e != nil {
			return nil, e
		}
		if q.ID != id || q.Executable != nil || q.Cancelled || strings.TrimSuffix(q.Task.URL, "/") != c.host+path {
			return nil, errPipeline
		}
		plan.Data["queueId"] = id
		plan.Apply = func() (AdminResult, error) {
			if _, e := c.adminPost(ctx, "/queue/cancelItem?id="+p["id"], nil); e != nil {
				return nil, e
			}
			var after jenkins.QueueItem
			if e := c.adminGet(ctx, route, url.Values{"tree": {"id,cancelled,executable[number]"}}, &after); e != nil || after.ID != id || !after.Cancelled || after.Executable != nil {
				return nil, errPipeline
			}
			return AdminResult{"state": "verified", "queueId": id}, nil
		}
		return plan, nil
	}
	n, e := adminPositive(p["build"])
	if e != nil {
		return nil, e
	}
	plan.Data["build"] = n
	run := path + "/" + p["build"]
	switch action {
	case "input", "approve", "deny":
		return c.adminInput(ctx, plan, run, action, p)
	case "changes", "rebuild", "replay", "restart":
		if p.Only("job", "build") != nil && (action != "restart" || p.Only("job", "build", "stage") != nil) && (action != "replay" || p.Only("job", "build", "script") != nil) {
			return nil, errPipeline
		}
	default:
		return nil, errPipeline
	}
	var build jenkins.Build
	fields := "number,building,result,timestamp"
	if action == "rebuild" {
		fields += ",actions[_class,parameters[name,value]]"
	}
	if action == "changes" {
		fields += ",changeSets[items[commitId,timestamp]]"
	}
	if e = c.adminGet(ctx, run+"/api/json", url.Values{"tree": {fields}}, &build); e != nil {
		return nil, e
	}
	if build.Number != n {
		return nil, errPipeline
	}
	plan.Data["timestamp"] = build.Timestamp
	if action == "changes" {
		if build.ChangeSets == nil {
			return nil, errPipeline
		}
		commits := []AdminResult{}
		for _, set := range build.ChangeSets {
			for _, item := range set.Items {
				commits = append(commits, AdminResult{"commit": item.CommitID, "timestamp": item.Timestamp})
			}
		}
		plan.Data["commits"] = commits
		return plan, nil
	}
	if build.Building || build.Timestamp <= 0 || build.Result == "" {
		return nil, errPipeline
	}
	switch action {
	case "rebuild":
		defs, e := c.GetJobParameters(job)
		if e != nil {
			return nil, e
		}
		values := url.Values{}
		for _, v := range build.Parameters() {
			if v.Name == "" || output.IsSecretKey(v.Name) || v.Value() == "****" || v.Value() == "null" || values.Has(v.Name) {
				return nil, errPipeline
			}
			values.Set(v.Name, v.Value())
		}
		if len(defs) != len(values) {
			return nil, errPipeline
		}
		names := []string{}
		for _, d := range defs {
			if d.IsSecret() || output.IsSecretKey(d.Class) || !values.Has(d.Name) {
				return nil, errPipeline
			}
			names = append(names, d.Name)
		}
		plan.Data["parameters"] = names
		plan.Apply = func() (AdminResult, error) {
			endpoint := path + "/build"
			if len(values) > 0 {
				endpoint = path + "/buildWithParameters"
			}
			resp, e := c.postOnceResponseContext(ctx, endpoint, strings.NewReader(values.Encode()), "application/x-www-form-urlencoded")
			if e != nil {
				return nil, e
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return nil, errPipeline
			}
			id, e := c.queueIDFromLocation(resp.Header.Get("Location"))
			if e != nil {
				return nil, e
			}
			return AdminResult{"state": "accepted", "queueId": id}, nil
		}
	case "replay":
		endpoint := run + "/replay/rebuild"
		form := url.Values{}
		if script, ok := p["script"]; ok {
			if strings.TrimSpace(script) == "" {
				return nil, errPipeline
			}
			endpoint = run + "/replay/run"
			b, _ := json.Marshal(map[string]string{"mainScript": script})
			form.Set("json", string(b))
		}
		plan.Data["replacement"] = p["script"] != ""
		plan.Apply = func() (AdminResult, error) {
			code, e := c.adminPost(ctx, endpoint, form)
			if e != nil || code != 302 && code != 303 {
				return nil, errPipeline
			}
			return AdminResult{"state": "accepted", "buildVerified": false}, nil
		}
	case "restart":
		if strings.TrimSpace(p["stage"]) == "" {
			return nil, errPipeline
		}
		plan.Data["stage"] = p["stage"]
		plan.Apply = func() (AdminResult, error) {
			form := url.Values{"stageName": {p["stage"]}}
			resp, e := c.postOnceResponseContext(ctx, run+"/restart/restartPipeline", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
			if e != nil {
				return nil, e
			}
			defer func() { _ = resp.Body.Close() }()
			var reply struct {
				Success any
				Data    struct{ Success any }
			}
			if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&reply) != nil || fmt.Sprint(reply.Success) != "true" && fmt.Sprint(reply.Data.Success) != "true" {
				return nil, errPipeline
			}
			return AdminResult{"state": "accepted", "buildVerified": false}, nil
		}
	}
	return plan, nil
}

func (c *Client) adminInput(ctx context.Context, plan *AdminPlan, run, action string, p AdminRequest) (*AdminPlan, error) {
	if action == "input" && p.Only("job", "build") != nil || action == "approve" && p.Only("job", "build", "id", "params") != nil || action == "deny" && p.Only("job", "build", "id") != nil {
		return nil, errPipeline
	}
	var payload inputActionPayload
	if e := c.adminGet(ctx, run+"/api/json", url.Values{"tree": {pendingInputTree}}, &payload); e != nil {
		return nil, e
	}
	if payload.Actions == nil {
		return nil, errPipeline
	}
	items := []AdminResult{}
	var fields []jenkins.ParameterDefinition
	for _, a := range payload.Actions {
		if !strings.Contains(a.Class, "InputAction") {
			continue
		}
		for _, x := range a.Executions {
			if x.Settled {
				continue
			}
			names := []string{}
			for _, d := range x.Input.Parameters {
				names = append(names, d.Name)
			}
			items = append(items, AdminResult{"id": x.ID, "parameters": names})
			if x.ID == p["id"] {
				fields = x.Input.Parameters
				plan.Data["id"] = x.ID
				plan.Data["parameters"] = names
			}
		}
	}
	if action == "input" {
		plan.Data["pending"] = items
		return plan, nil
	}
	if plan.Data["id"] == nil || ValidateConfigJob(p["id"]) != nil || strings.Contains(p["id"], "/") {
		return nil, errPipeline
	}
	target := run + "/input/" + url.PathEscape(p["id"]) + "/abort"
	form := url.Values{}
	if action == "approve" {
		params := map[string]string{}
		if raw, ok := p["params"]; ok && json.Unmarshal([]byte(raw), &params) != nil {
			return nil, errPipeline
		}
		if len(fields) != len(params) {
			return nil, errPipeline
		}
		target = run + "/input/" + url.PathEscape(p["id"]) + "/proceedEmpty"
		if len(fields) > 0 {
			values := []map[string]string{}
			for _, d := range fields {
				v, ok := params[d.Name]
				if !ok || d.IsSecret() || output.IsSecretKey(d.Name) || output.IsSecretKey(d.Class) {
					return nil, errPipeline
				}
				values = append(values, map[string]string{"name": d.Name, "value": v})
			}
			target = strings.TrimSuffix(target, "Empty")
			raw, _ := json.Marshal(map[string]any{"parameter": values})
			form.Set("json", string(raw))
		}
	}
	plan.Apply = func() (AdminResult, error) {
		if _, e := c.adminPost(ctx, target, form); e != nil {
			return nil, e
		}
		var after inputActionPayload
		if e := c.adminGet(ctx, run+"/api/json", url.Values{"tree": {pendingInputTree}}, &after); e != nil || after.Actions == nil {
			return nil, errPipeline
		}
		for _, a := range after.Actions {
			for _, x := range a.Executions {
				if !x.Settled && x.ID == p["id"] {
					return nil, errPipeline
				}
			}
		}
		return AdminResult{"state": "verified", "pending": false}, nil
	}
	return plan, nil
}
