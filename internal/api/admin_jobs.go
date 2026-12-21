package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

type adminJobIdentity struct {
	Name  string              `json:"fullName"`
	Class string              `json:"_class"`
	Jobs  *[]adminJobIdentity `json:"jobs"`
}

func (c *Client) adminJobIdentity(ctx context.Context, job string) (adminJobIdentity, error) {
	var identity adminJobIdentity
	path, err := adminJobPath(job)
	if err != nil {
		return identity, err
	}
	err = c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"fullName,_class,jobs[fullName,_class]"}}, &identity)
	if err != nil {
		return identity, err
	}
	if identity.Name != job || jobConfigRootForClass(identity.Class) == "" {
		return identity, controlError("job identity or class is unsupported")
	}
	return identity, nil
}

func adminJobContainer(class string) bool {
	return class == jobFolderClass || class == jobMultibranchClass
}

func (c *Client) adminJobParent(ctx context.Context, job string) (string, string, error) {
	i := strings.LastIndexByte(job, '/')
	if _, err := adminJobPath(job); err != nil {
		return "", "", err
	}
	if i < 1 {
		return "", "", controlError("operation requires a job inside ALPHA or BETA")
	}
	parent, name := job[:i], job[i+1:]
	if strings.TrimSpace(name) != name {
		return "", "", controlError("job name must not start or end in whitespace")
	}
	identity, err := c.adminJobIdentity(ctx, parent)
	if err != nil {
		return "", "", err
	}
	if identity.Class != jobFolderClass {
		return "", "", controlError("parent must be a regular Jenkins folder")
	}
	return parent, name, nil
}

func (c *Client) adminJobAbsent(ctx context.Context, job string) error {
	_, err := c.adminJobIdentity(ctx, job)
	if errors.Is(err, ErrAdminNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return controlError("destination already exists")
}

func (c *Client) adminJobConfig(ctx context.Context, identity adminJobIdentity) ([]byte, string, error) {
	data, err := c.GetJobConfig(ctx, identity.Name)
	if err != nil {
		return nil, "", err
	}
	root, err := parseAdminJobXML(data)
	if err != nil || root.name.Local != jobConfigRootForClass(identity.Class) {
		return nil, "", controlError("configuration class does not match job")
	}
	digest, err := adminJobConfigHash(data)
	return data, digest, err
}

func adminJobWriteData(data []byte) error {
	if bytes.Contains(data, []byte("********")) {
		return controlError("possible masked secret in job configuration; full configure access required")
	}
	return ValidateConfigXML(data)
}

func (c *Client) adminJobIdle(ctx context.Context, identity adminJobIdentity) (int, error) {
	if adminJobContainer(identity.Class) {
		if identity.Jobs == nil || len(*identity.Jobs) != 0 {
			return 0, controlError("operation requires an empty container with visible child inventory")
		}
		return 0, nil
	}
	path, _ := adminJobPath(identity.Name)
	var actual struct {
		Name    string `json:"fullName"`
		InQueue *bool  `json:"inQueue"`
		Builds  *[]struct {
			Number   int   `json:"number"`
			Building *bool `json:"building"`
		} `json:"builds"`
	}
	err := c.adminGet(ctx, path+"/api/json", url.Values{"tree": {"fullName,inQueue,builds[number,building]"}}, &actual)
	if err != nil {
		return 0, err
	}
	if actual.Name != identity.Name || actual.InQueue == nil || actual.Builds == nil || *actual.InQueue {
		return 0, controlError("job is queued or idle state cannot be established")
	}
	last := 0
	for _, b := range *actual.Builds {
		if b.Building == nil || *b.Building || b.Number <= 0 {
			return 0, controlError("job has active builds or incomplete build state")
		}
		last = max(last, b.Number)
	}
	return last, nil
}

func (c *Client) adminJobs(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	switch action {
	case "create-folder", "create-freestyle", "create-multibranch":
		return c.adminCreateJob(ctx, action, p)
	case "fingerprint":
		if p.Only("xml") != nil {
			return nil, controlError("expected job XML")
		}
		hash, err := adminJobConfigHash([]byte(p["xml"]))
		if err != nil {
			return nil, err
		}
		return &AdminPlan{Data: AdminResult{"configuration_sha256": hash}}, nil
	case "drift":
		return c.adminJobsDrift(ctx, p)
	case "patch", "rollback", "history":
		return c.adminChangeJobConfig(ctx, action, p)
	case "rename", "move", "delete", "copy":
	default:
		return nil, controlError("unknown jobs administration action")
	}
	allowed := []string{"job"}
	if action != "delete" {
		allowed = append(allowed, "destination")
	}
	if err := p.Only(allowed...); err != nil {
		return nil, err
	}
	job := p["job"]
	parent, name, err := c.adminJobParent(ctx, job)
	if err != nil {
		return nil, err
	}
	identity, err := c.adminJobIdentity(ctx, job)
	if err != nil {
		return nil, err
	}
	data, digest, err := c.adminJobConfig(ctx, identity)
	if err != nil {
		return nil, err
	}
	plan := AdminResult{"job": job, "class": identity.Class, "configuration_sha256": digest}
	var dest, destParent, destName string
	if action != "delete" {
		dest = p["destination"]
		if dest == job || strings.HasPrefix(dest, job+"/") || ValidateConfigJob(dest) != nil {
			return nil, controlError("invalid destination")
		}
		destParent, destName, err = c.adminJobParent(ctx, dest)
		if err != nil {
			return nil, err
		}
		if err = c.adminJobAbsent(ctx, dest); err != nil {
			return nil, err
		}
		plan["destination"] = dest
		plan["destination_visible"] = false
	}
	path, _ := adminJobPath(job)
	if action == "copy" {
		if err := ValidateCopyXML(data); err != nil {
			return nil, err
		}
		if err := adminJobWriteData(data); err != nil {
			return nil, err
		}
		raw := fmt.Sprintf("%x", sha256.Sum256(data))
		plan["raw_sha256"] = raw
		return &AdminPlan{Data: plan, Apply: func() (AdminResult, error) {
			receipt, err := c.CopyJobConfig(ctx, job, dest, raw)
			if err != nil {
				return nil, err
			}
			return AdminResult{"job": job, "destination": dest, "verified": receipt.Verified, "configuration_sha256": receipt.ConfigurationSHA256}, nil
		}}, nil
	}
	last, err := c.adminJobIdle(ctx, identity)
	if err != nil {
		return nil, err
	}
	plan["last_visible_build"] = last
	form := url.Values{}
	switch action {
	case "delete":
		path += "/doDelete"
	case "rename":
		if parent != destParent {
			return nil, controlError("rename requires the same parent")
		}
		path += "/confirmRename"
		form.Set("newName", destName)
	case "move":
		if parent == destParent || name != destName {
			return nil, controlError("move requires another folder and preserves the job name")
		}
		path += "/move/move"
		form.Set("destination", "/"+destParent)
	}
	return &AdminPlan{Data: plan, Apply: func() (AdminResult, error) {
		status, err := c.adminPost(ctx, path, form)
		if err != nil {
			return nil, err
		}
		if err = c.adminJobAbsent(ctx, job); err != nil {
			return nil, controlError("mutation acknowledged but source absence not verified; do not repeat")
		}
		result := AdminResult{"job": job, "http_status": status, "source_not_visible": true, "verified": true}
		if dest != "" {
			actual, err := c.adminJobIdentity(ctx, dest)
			if err != nil || actual.Class != identity.Class {
				return nil, controlError("mutation acknowledged but destination identity not verified; do not repeat")
			}
			_, hash, err := c.adminJobConfig(ctx, actual)
			result["destination"] = dest
			result["configuration_verified"] = err == nil && hash == digest
			if hash != "" {
				result["configuration_sha256"] = hash
			}
			result["verified"] = result["configuration_verified"]
		}
		return result, nil
	}}, nil
}

func (c *Client) adminCreateJob(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	allowed := []string{"job"}
	if action == "create-multibranch" {
		allowed = append(allowed, "branch", "script")
	}
	if err := p.Only(allowed...); err != nil {
		return nil, err
	}
	job := p["job"]
	parent, name, err := c.adminJobParent(ctx, job)
	if err != nil {
		return nil, err
	}
	if err = c.adminJobAbsent(ctx, job); err != nil {
		return nil, err
	}
	var body, class string
	switch action {
	case "create-folder":
		class = jobFolderClass
		body = "<" + class + "><properties/></" + class + ">"
	case "create-freestyle":
		class = jobFreestyleClass
		body = "<project><disabled>true</disabled><properties/><builders/><publishers/><buildWrappers/><triggers/></project>"
	case "create-multibranch":
		branch, script := p["branch"], p["script"]
		if !validAdminBranch(branch) || !validAdminScript(script) {
			return nil, controlError("literal branch and repository-relative script required")
		}
		class = jobMultibranchClass
		top, _, _ := strings.Cut(job, "/")
		root, ok := scmRoots()[top]
		if !ok || root.URL == "" || root.Credentials == "" {
			return nil, controlError("missing SCM root configuration")
		}
		remote, credentials := jobXMLText(root.URL), jobXMLText(root.Credentials)
		body = "<" + class + "><sources class=\"jenkins.branch.MultiBranchProject$BranchSourceList\"><data><jenkins.branch.BranchSource><source class=\"jenkins.plugins.git.GitSCMSource\"><id>scm</id><remote>" + remote + "</remote><credentialsId>" + credentials + "</credentialsId><traits><jenkins.plugins.git.traits.BranchDiscoveryTrait/><jenkins.scm.impl.trait.WildcardSCMHeadFilterTrait><includes>" + jobXMLText(branch) + "</includes><excludes></excludes></jenkins.scm.impl.trait.WildcardSCMHeadFilterTrait></traits></source><strategy class=\"jenkins.branch.DefaultBranchPropertyStrategy\"><properties class=\"empty-list\"/></strategy></jenkins.branch.BranchSource></data></sources><factory class=\"org.jenkinsci.plugins.workflow.multibranch.WorkflowBranchProjectFactory\"><scriptPath>" + jobXMLText(script) + "</scriptPath></factory><triggers/></" + class + ">"
	}
	if err := ValidateConfigXML([]byte(body)); err != nil {
		return nil, err
	}
	digest, err := adminJobConfigHash([]byte(body))
	if err != nil {
		return nil, err
	}
	plan := AdminResult{"job": job, "class": class, "destination_visible": false, "requested_configuration_sha256": digest}
	if action == "create-multibranch" {
		plan["may_index_and_build"] = true
	}
	if action == "create-freestyle" {
		plan["disabled"] = true
	}
	parentPath, _ := adminJobPath(parent)
	path := parentPath + "/createItem?" + url.Values{"name": {name}}.Encode()
	return &AdminPlan{Data: plan, Apply: func() (AdminResult, error) {
		status, err := c.adminXML(ctx, path, http.MethodPost, []byte(body))
		if err != nil {
			return nil, err
		}
		actual, err := c.adminJobIdentity(ctx, job)
		if err != nil || actual.Class != class {
			return nil, controlError("creation acknowledged but job identity not verified; do not repeat")
		}
		data, hash, err := c.adminJobConfig(ctx, actual)
		if err != nil {
			return nil, controlError("creation acknowledged but configuration not verified; do not repeat")
		}
		root, err := parseAdminJobXML(data)
		if err != nil {
			return nil, err
		}
		verified := true
		if action == "create-freestyle" {
			disabled := root.one("disabled")
			verified = disabled != nil && disabled.value == "true"
		}
		if action == "create-multibranch" {
			wanted, _ := parseAdminJobXML([]byte(body))
			for _, path := range [][]string{{"sources", "data", "jenkins.branch.BranchSource", "source", "remote"}, {"sources", "data", "jenkins.branch.BranchSource", "source", "credentialsId"}, {"sources", "data", "jenkins.branch.BranchSource", "source", "traits", "jenkins.scm.impl.trait.WildcardSCMHeadFilterTrait", "includes"}, {"factory", "scriptPath"}} {
				node := root.one(path...)
				verified = verified && node != nil && node.value == wanted.one(path...).value
			}
		}
		return AdminResult{"job": job, "class": class, "http_status": status, "verified": verified, "configuration_sha256": hash}, nil
	}}, nil
}

var adminRevisionPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{2}-[0-9]{2}-[0-9]{2}$`)

func validAdminRevision(value string) bool {
	_, err := time.Parse("2006-01-02_15-04-05", value)
	return adminRevisionPattern.MatchString(value) && err == nil
}

func validAdminHash(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == sha256.Size && value == strings.ToLower(value)
}

func (c *Client) adminChangeJobConfig(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	var allowed []string
	switch action {
	case "patch":
		allowed = []string{"job", "intent", "name", "value"}
	case "rollback":
		allowed = []string{"job", "revision", "expected_sha256"}
	case "history":
		allowed = []string{"job"}
	}
	if err := p.Only(allowed...); err != nil {
		return nil, err
	}
	job := p["job"]
	if _, _, err := c.adminJobParent(ctx, job); err != nil {
		return nil, err
	}
	identity, err := c.adminJobIdentity(ctx, job)
	if err != nil {
		return nil, err
	}
	data, digest, err := c.adminJobConfig(ctx, identity)
	if err != nil {
		return nil, err
	}
	path, _ := adminJobPath(job)
	plan := AdminResult{"job": job, "class": identity.Class, "before_sha256": digest}
	if action == "history" {
		var history struct {
			Entries *[]struct {
				Date      string `json:"date"`
				HasConfig bool   `json:"hasConfig"`
			} `json:"jobConfigHistory"`
		}
		if err := c.adminGet(ctx, path+"/jobConfigHistory/api/json", nil, &history); err != nil {
			return nil, err
		}
		if history.Entries == nil {
			return nil, controlError("history response was incomplete")
		}
		revisions := []string{}
		for _, entry := range *history.Entries {
			if entry.HasConfig && validAdminRevision(entry.Date) {
				revisions = append(revisions, entry.Date)
			}
		}
		plan["available_revisions"] = revisions
		plan["retained_visible_history_only"] = true
		return &AdminPlan{Data: plan}, nil
	}
	if err := adminJobWriteData(data); err != nil {
		return nil, err
	}
	var next []byte
	if action == "patch" {
		next, err = patchAdminJobConfig(data, p)
		if err != nil {
			return nil, err
		}
		plan["intent"] = p["intent"]
	} else {
		if !validAdminRevision(p["revision"]) || !validAdminHash(p["expected_sha256"]) || p["expected_sha256"] != digest {
			return nil, controlError("rollback requires an exact history revision and current configuration fingerprint")
		}
		next, err = c.adminRead(ctx, path+"/jobConfigHistory/configOutput", url.Values{"type": {"raw"}, "timestamp": {p["revision"]}})
		if err != nil {
			return nil, err
		}
		root, err := parseAdminJobXML(next)
		if err != nil || root.name.Local != jobConfigRootForClass(identity.Class) {
			return nil, controlError("stored revision unavailable or wrong configuration class")
		}
		if err := adminJobWriteData(next); err != nil {
			return nil, err
		}
		plan["revision"] = p["revision"]
	}
	target, err := adminJobConfigHash(next)
	if err != nil {
		return nil, err
	}
	plan["after_sha256"] = target
	if digest == target {
		plan["already_current"] = true
		return &AdminPlan{Data: plan}, nil
	}
	return &AdminPlan{Data: plan, Apply: func() (AdminResult, error) {
		if status, err := c.adminXML(ctx, path+"/config.xml", http.MethodPost, next); err != nil || status != http.StatusOK {
			return nil, err
		}
		actual, err := c.adminJobIdentity(ctx, job)
		if err != nil || actual.Class != identity.Class {
			return nil, controlError("configuration submitted but job identity not verified; do not repeat")
		}
		_, hash, err := c.adminJobConfig(ctx, actual)
		if err != nil {
			return nil, controlError("configuration submitted but readback unavailable; do not repeat")
		}
		return AdminResult{"job": job, "before_sha256": digest, "requested_sha256": target, "actual_sha256": hash, "verified": hash == target}, nil
	}}, nil
}

func (c *Client) adminJobsDrift(ctx context.Context, p AdminRequest) (*AdminPlan, error) {
	if err := p.Only("folder", "manifest"); err != nil {
		return nil, err
	}
	folder := p["folder"]
	identity, err := c.adminJobIdentity(ctx, folder)
	if err != nil {
		return nil, err
	}
	if identity.Class != jobFolderClass {
		return nil, controlError("drift root must be a regular folder")
	}
	var manifest map[string]string
	if json.Unmarshal([]byte(p["manifest"]), &manifest) != nil || manifest == nil || len(manifest) > 1000 {
		return nil, controlError("manifest must map up to 1000 canonical job paths to configuration fingerprints")
	}
	for job, hash := range manifest {
		if _, err := adminJobPath(job); err != nil || !strings.HasPrefix(job, folder+"/") || !validAdminHash(hash) {
			return nil, controlError("invalid manifest entry")
		}
	}
	var rows []AdminResult
	queue := []adminJobIdentity{identity}
	seen := map[string]bool{folder: true}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.Jobs == nil {
			return nil, controlError("visible folder inventory was incomplete")
		}
		for _, child := range *current.Jobs {
			if _, err := adminJobPath(child.Name); err != nil || !strings.HasPrefix(child.Name, current.Name+"/") || strings.Count(child.Name, "/") != strings.Count(current.Name, "/")+1 || seen[child.Name] || len(seen) >= 1001 {
				return nil, controlError("invalid or oversized folder inventory")
			}
			seen[child.Name] = true
			row := AdminResult{"job": child.Name, "status": "unexpected_visible_job"}
			expected, wanted := manifest[child.Name]
			if jobConfigRootForClass(child.Class) == "" {
				row["status"] = "unsupported_class"
			} else if wanted {
				_, hash, err := c.adminJobConfig(ctx, child)
				if err != nil {
					row["status"] = "config_unavailable"
				} else {
					row["actual_sha256"] = hash
					row["expected_sha256"] = expected
					row["status"] = "changed"
					if hash == expected {
						row["status"] = "matches"
					}
				}
			}
			if child.Class == jobFolderClass {
				sub, err := c.adminJobIdentity(ctx, child.Name)
				if err != nil || sub.Class != jobFolderClass {
					return nil, controlError("nested folder inventory was incomplete")
				}
				queue = append(queue, sub)
			}
			rows = append(rows, row)
		}
	}
	for job, hash := range manifest {
		if !seen[job] {
			rows = append(rows, AdminResult{"job": job, "status": "missing_or_not_visible", "expected_sha256": hash})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["job"].(string) < rows[j]["job"].(string) })
	if rows == nil {
		rows = []AdminResult{}
	}
	return &AdminPlan{Data: AdminResult{"folder": folder, "items": rows, "scope": "visible regular folders and standalone/multibranch job containers; computed branch children excluded"}}, nil
}
