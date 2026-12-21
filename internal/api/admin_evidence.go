package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ysmaoui/jkit/internal/jenkins"
	"github.com/ysmaoui/jkit/internal/output"
)

type evidenceBuild struct {
	Job      string `json:"job"`
	Number   int    `json:"build"`
	Building *bool  `json:"building"`
	Result   string `json:"result"`
	Duration int64  `json:"durationMillis"`
	URL      string `json:"url"`
}

func (c *Client) evidenceBuild(ctx context.Context, job string, number int) (evidenceBuild, string, error) {
	path, err := adminJobPath(job)
	if err != nil || number < 1 || !strings.Contains(job, "/") {
		return evidenceBuild{}, "", errors.New("expected canonical job and explicit build number")
	}
	path += "/" + strconv.Itoa(number)
	var b struct {
		Number   int    `json:"number"`
		Building *bool  `json:"building"`
		Result   string `json:"result"`
		Duration int64  `json:"duration"`
		URL      string `json:"url"`
	}
	err = c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"number,building,result,duration,url"}}, &b)
	if err != nil {
		return evidenceBuild{}, "", err
	}
	if b.Number != number || b.Building == nil || b.URL != c.host+path+"/" || (!*b.Building && b.Result == "") {
		return evidenceBuild{}, "", errors.New("build identity or state mismatch")
	}
	return evidenceBuild{Job: job, Number: number, Building: b.Building, Result: evidenceResult(b.Result), Duration: b.Duration, URL: b.URL}, path, nil
}

func evidenceResult(status string) string {
	switch status {
	case "SUCCESS", "FAILURE", "UNSTABLE", "ABORTED", "NOT_BUILT", "SKIPPED", "IN_PROGRESS", "PAUSED_PENDING_INPUT", "QUEUED", "UNKNOWN":
		return status
	default:
		return "UNKNOWN"
	}
}

func evidenceBound(p AdminRequest, key string, fallback, max int) (int, error) {
	if p[key] == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(p[key])
	if err != nil || n < 1 || n > max || p[key] != strconv.Itoa(n) {
		return 0, errors.New("invalid evidence limit")
	}
	return n, nil
}

func (c *Client) evidenceStages(ctx context.Context, job string, number int, path string) ([]jenkins.Stage, bool, error) {
	var response jenkins.PGVResponse
	err := c.adminGet(ctx, path+"/stages/tree", nil, &response)
	if err == nil {
		if response.Status != "ok" || response.Data.Stages == nil {
			return nil, false, errors.New("unavailable PGV stage graph")
		}
		stages := jenkins.FlattenPGVTree(response.Data.Stages)
		return stages, response.Data.Complete, jenkins.ValidateStageGraph(stages)
	}
	if !errors.Is(err, ErrAdminNotFound) {
		return nil, false, err
	}
	var stages []jenkins.Stage
	if err := c.adminGet(ctx, evidenceBluePath(job, number), url.Values{"limit": {"1000"}, "tree": {"id,displayName,result,durationInMillis,firstParent,type"}}, &stages); err != nil {
		return nil, false, err
	}
	if stages == nil {
		return nil, false, errors.New("unavailable Blue Ocean stage graph")
	}
	// Blue Ocean's bounded response cannot establish graph completeness.
	return stages, false, jenkins.ValidateStageGraph(stages)
}

func evidenceBluePath(job string, number int) string {
	return fmt.Sprintf("/blue/rest/organizations/jenkins/pipelines/%s/runs/%d/nodes/", normalizeBluePath(job), number)
}

type evidenceReference struct {
	Job   string `json:"job"`
	Build int    `json:"build"`
}

func (c *Client) evidenceReference(href string) (evidenceReference, bool) {
	u, err := url.Parse(href)
	base, baseErr := url.Parse(c.host)
	if err != nil || baseErr != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.Scheme != "" && !originForURL(base).allows(u) || u.Scheme == "" && u.Host != "" {
		return evidenceReference{}, false
	}
	path := u.EscapedPath()
	prefix := base.EscapedPath()
	if prefix != "" && strings.HasPrefix(path, prefix+"/") {
		path = strings.TrimPrefix(path, prefix)
	} else if prefix != "" && u.IsAbs() {
		return evidenceReference{}, false
	}
	const blue = "/blue/rest/organizations/jenkins/pipelines/"
	sep, end := "", ""
	if strings.HasPrefix(path, blue) {
		path, sep, end = strings.TrimPrefix(path, blue), "/pipelines/", "/runs/"
	} else if strings.HasPrefix(path, "/job/") {
		path, sep = strings.TrimPrefix(path, "/job/"), "/job/"
	} else {
		return evidenceReference{}, false
	}
	path = strings.TrimSuffix(path, "/")
	var names, build string
	var found bool
	if end == "" {
		at := strings.LastIndexByte(path, '/')
		if at < 0 {
			return evidenceReference{}, false
		}
		names, build = path[:at], path[at+1:]
	} else {
		names, build, found = strings.Cut(path, end)
		if !found {
			return evidenceReference{}, false
		}
	}
	n, err := strconv.Atoi(build)
	if err != nil || n < 1 || build != strconv.Itoa(n) {
		return evidenceReference{}, false
	}
	parts := strings.Split(names, sep)
	for i, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || strings.Contains(decoded, "/") {
			return evidenceReference{}, false
		}
		parts[i] = decoded
	}
	job := strings.Join(parts, "/")
	if _, err := adminJobPath(job); err != nil || !strings.Contains(job, "/") {
		return evidenceReference{}, false
	}
	return evidenceReference{Job: job, Build: n}, true
}

func (c *Client) evidenceDownstream(ctx context.Context, root evidenceReference, depth, limit int) (AdminResult, error) {
	type visit struct {
		Ref   evidenceReference
		Depth int
	}
	type edge struct {
		From evidenceReference `json:"from"`
		To   evidenceReference `json:"to"`
	}
	queue := []visit{{root, 0}}
	seen := map[evidenceReference]bool{root: true}
	builds := make([]evidenceBuild, 0)
	edges := make([]edge, 0)
	gaps := make([]AdminResult, 0)
	failures := make([]evidenceBuild, 0)
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		b, _, err := c.evidenceBuild(ctx, v.Ref.Job, v.Ref.Build)
		if err != nil {
			if v.Depth == 0 {
				return nil, err
			}
			gaps = append(gaps, AdminResult{"build": v.Ref, "reason": "build_unavailable"})
			continue
		}
		builds = append(builds, b)
		if !*b.Building && (b.Result == "FAILURE" || b.Result == "UNSTABLE" || b.Result == "ABORTED") {
			failures = append(failures, b)
		}
		if v.Depth == depth {
			gaps = append(gaps, AdminResult{"build": v.Ref, "reason": "depth_limit"})
			continue
		}
		var nodes []struct {
			Actions *[]struct {
				Class string `json:"_class"`
				Link  struct {
					Href string `json:"href"`
				} `json:"link"`
				Links struct {
					Self struct {
						Href string `json:"href"`
					} `json:"self"`
				} `json:"_links"`
			} `json:"actions"`
		}
		err = c.adminGet(ctx, evidenceBluePath(v.Ref.Job, v.Ref.Build), url.Values{"limit": {"1000"}, "tree": {"actions[_class,link[href],_links[self[href]]]"}}, &nodes)
		if err != nil || nodes == nil {
			gaps = append(gaps, AdminResult{"build": v.Ref, "reason": "downstream_source_unavailable"})
			continue
		}
		if len(nodes) >= 1000 {
			gaps = append(gaps, AdminResult{"build": v.Ref, "reason": "node_limit"})
		}
		missing, invalid, capped := false, false, false
		for _, node := range nodes {
			if node.Actions == nil {
				missing = true
				continue
			}
			for _, a := range *node.Actions {
				if a.Class != "io.jenkins.blueocean.listeners.NodeDownstreamBuildAction" {
					continue
				}
				href := a.Link.Href
				if href == "" {
					href = a.Links.Self.Href
				}
				child, ok := c.evidenceReference(href)
				if !ok {
					invalid = true
					continue
				}
				if len(seen) >= limit && !seen[child] {
					capped = true
					continue
				}
				if len(edges) >= 1000 {
					capped = true
					continue
				}
				edges = append(edges, edge{v.Ref, child})
				if !seen[child] {
					seen[child] = true
					queue = append(queue, visit{child, v.Depth + 1})
				}
			}
		}
		for _, gap := range []struct {
			condition bool
			reason    string
		}{{missing, "actions_unavailable"}, {invalid, "untrusted_or_unsupported_reference"}, {capped, "reference_limit"}} {
			if gap.condition {
				gaps = append(gaps, AdminResult{"build": v.Ref, "reason": gap.reason})
			}
		}
	}
	return AdminResult{"root": root, "builds": builds, "edges": edges, "failures": failures, "gaps": gaps, "complete": false, "source": "blue-ocean-downstream-node-actions", "depth": depth, "limit": limit}, nil
}

func safeEvidenceStage(s jenkins.Stage) AdminResult {
	return AdminResult{"id": output.StripControl(s.ID), "name": output.StripControl(output.RedactURLCredentials(s.Name)), "result": evidenceResult(s.Status), "durationMillis": s.DurationMillis}
}

func (c *Client) evidenceWait(ctx context.Context, job string, number int, p AdminRequest) (AdminResult, error) {
	seconds, err := evidenceBound(p, "timeout", 60, 120)
	if err != nil {
		return nil, err
	}
	interval, err := evidenceBound(p, "interval", 2, 10)
	if err != nil {
		return nil, err
	}
	if (p["stage"] == "") == (p["stageId"] == "") {
		return nil, errors.New("select exactly one stage or stageId")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	result := AdminResult{"job": job, "build": number, "finished": false, "state": "waiting"}
	for {
		b, path, err := c.evidenceBuild(ctx, job, number)
		if err != nil {
			if ctx.Err() != nil {
				result["state"] = "timeout"
				return result, nil
			}
			return nil, err
		}
		stages, complete, err := c.evidenceStages(ctx, job, number, path)
		if err != nil {
			if ctx.Err() != nil {
				result["state"] = "timeout"
				return result, nil
			}
			return nil, err
		}
		paths, err := jenkins.QualifiedStagePaths(stages)
		if err != nil {
			return nil, errors.New("invalid stage paths")
		}
		var found *jenkins.Stage
		for _, stage := range stages {
			if p["stageId"] != "" && p["stageId"] == stage.ID || p["stage"] != "" && (p["stage"] == stage.Name || p["stage"] == paths[stage.ID]) {
				if found != nil {
					return nil, errors.New("ambiguous stage, select exact stageId")
				}
				found = &stage
			}
		}
		result["building"] = *b.Building
		result["graphComplete"] = complete
		if found != nil {
			result["stage"] = safeEvidenceStage(*found)
			switch found.Status {
			case "SUCCESS", "FAILURE", "UNSTABLE", "ABORTED":
				result["finished"] = true
				result["state"] = "terminal"
				return result, nil
			}
		}
		if !*b.Building {
			result["finished"] = true
			result["state"] = "build_finished_without_terminal_stage"
			return result, nil
		}
		timer := time.NewTimer(time.Duration(interval) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			result["state"] = "timeout"
			return result, nil
		case <-timer.C:
		}
	}
}

var evidenceSHA = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)
var evidenceHTML = template.Must(template.New("report").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><title>Jenkins build evidence</title><style>body{font:16px system-ui;color:#17202a;background:#fafafa;margin:2rem;max-width:1000px}pre{white-space:pre-wrap;overflow-wrap:anywhere;background:white;padding:1rem;border:1px solid #ddd}</style><h1>Jenkins build evidence</h1><pre>{{.}}</pre></html>`))

func (c *Client) evidenceExport(ctx context.Context, job string, number int, out string) (AdminResult, error) {
	if out == "" {
		return nil, errors.New("existing output directory required")
	}
	dir, err := filepath.Abs(out)
	if err != nil {
		return nil, errors.New("invalid output directory")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("existing output directory required")
	}
	b, path, err := c.evidenceBuild(ctx, job, number)
	if err != nil {
		return nil, err
	}
	data := AdminResult{"build": b, "complete": false, "gaps": []string{}}
	gaps := []string{}
	stages, complete, err := c.evidenceStages(ctx, job, number, path)
	if err != nil {
		gaps = append(gaps, "stages_unavailable")
	} else {
		items := make([]AdminResult, 0, len(stages))
		for _, stage := range stages {
			items = append(items, safeEvidenceStage(stage))
		}
		data["stages"] = items
		data["graphComplete"] = complete
	}
	var source buildSourcesPayload
	if err := c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"actions[_class,lastBuiltRevision[SHA1],revision[hash]]"}}, &source); err != nil || source.Actions == nil {
		gaps = append(gaps, "sources_unavailable")
	} else {
		shas := []string{}
		for _, a := range source.Actions {
			if a.LastBuiltRevision != nil && evidenceSHA.MatchString(a.LastBuiltRevision.SHA1) {
				shas = append(shas, a.LastBuiltRevision.SHA1)
			}
			if a.Revision != nil && evidenceSHA.MatchString(a.Revision.Hash) {
				shas = append(shas, a.Revision.Hash)
			}
		}
		data["scmHashes"] = shas
		if len(shas) == 0 {
			gaps = append(gaps, "scm_hashes_unresolved")
		}
	}
	var tests struct {
		Fail *int `json:"failCount"`
		Pass *int `json:"passCount"`
		Skip *int `json:"skipCount"`
	}
	if err := c.adminGet(ctx, path+"/testReport/api/json", url.Values{"tree": {"failCount,passCount,skipCount"}}, &tests); err != nil || tests.Fail == nil || tests.Pass == nil || tests.Skip == nil {
		gaps = append(gaps, "test_summary_unavailable")
	} else {
		data["tests"] = AdminResult{"fail": *tests.Fail, "pass": *tests.Pass, "skip": *tests.Skip}
	}
	data["gaps"] = gaps
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false) // html/template escapes the JSON text.
	if err := encoder.Encode(data); err != nil {
		return nil, errors.New("unable to encode evidence")
	}
	f, err := os.CreateTemp(dir, "jenkins-evidence-*.html")
	if err != nil {
		return nil, errors.New("unable to create private evidence file")
	}
	name := f.Name()
	err = evidenceHTML.Execute(f, body.String())
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(name)
		return nil, errors.New("evidence file write failed")
	}
	return AdminResult{"file": name, "complete": false, "gaps": gaps}, nil
}

func (c *Client) adminEvidence(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	job := p["job"]
	if _, err := adminJobPath(job); err != nil {
		return nil, err
	}
	number, err := adminPositive(p["build"])
	if err != nil {
		return nil, errors.New("explicit build number required")
	}
	var result AdminResult
	switch action {
	case "downstream":
		if err = p.Only("job", "build", "depth", "limit"); err != nil {
			return nil, err
		}
		depth, err := evidenceBound(p, "depth", 3, 5)
		if err != nil {
			return nil, err
		}
		limit, err := evidenceBound(p, "limit", 30, 100)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		result, err = c.evidenceDownstream(ctx, evidenceReference{job, number}, depth, limit)
		if err != nil {
			return nil, err
		}
	case "wait-stage":
		if err = p.Only("job", "build", "stage", "stageId", "timeout", "interval"); err != nil {
			return nil, err
		}
		result, err = c.evidenceWait(ctx, job, number, p)
	case "export":
		if err = p.Only("job", "build", "out"); err != nil {
			return nil, err
		}
		result, err = c.evidenceExport(ctx, job, number, p["out"])
	default:
		return nil, errors.New("unknown evidence action")
	}
	if err != nil {
		return nil, err
	}
	return &AdminPlan{Data: result}, nil
}
