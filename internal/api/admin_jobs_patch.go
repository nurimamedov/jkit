package api

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	jobFolderClass          = "com.cloudbees.hudson.plugins.folder.Folder"
	jobFreestyleClass       = "hudson.model.FreeStyleProject"
	jobPipelineClass        = "org.jenkinsci.plugins.workflow.job.WorkflowJob"
	jobMultibranchClass     = "org.jenkinsci.plugins.workflow.multibranch.WorkflowMultiBranchProject"
	jobSCMDefinition        = "org.jenkinsci.plugins.workflow.cps.CpsScmFlowDefinition"
	jobInlineDefinition     = "org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition"
	jobPipelineTriggers     = "org.jenkinsci.plugins.workflow.job.properties.PipelineTriggersJobProperty"
	jobParameterProperty    = "hudson.model.ParametersDefinitionProperty"
	jobTimerTrigger         = "hudson.triggers.TimerTrigger"
	jobParameterizedTrigger = "org.jenkinsci.plugins.parameterizedscheduler.ParameterizedTimerTrigger"
)

// Offsets permit editing one leaf or appending a known element while preserving
// every byte of unrelated Jenkins/plugin configuration, including unknown XML.
type adminJobNode struct {
	name                            xml.Name
	attrs                           []xml.Attr
	start, openEnd, closeStart, end int
	children                        []*adminJobNode
	value                           string
}

func parseAdminJobXML(data []byte) (*adminJobNode, error) {
	if err := ValidateConfigXML(data); err != nil {
		return nil, err
	}
	decoder := configXMLDecoder(data)
	offset := len(data) - len(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	var root *adminJobNode
	var stack []*adminJobNode
	for {
		before := int(decoder.InputOffset()) + offset
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, controlError("invalid job XML")
		}
		after := int(decoder.InputOffset()) + offset
		switch t := token.(type) {
		case xml.StartElement:
			n := &adminJobNode{name: t.Name, attrs: t.Attr, start: before, openEnd: after}
			if len(stack) == 0 {
				root = n
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			}
			stack = append(stack, n)
			if len(stack) > 128 {
				return nil, controlError("job XML exceeds depth limit")
			}
		case xml.EndElement:
			n := stack[len(stack)-1]
			n.closeStart, n.end = before, after
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].value += string(t)
			}
		}
	}
	if root == nil || root.name.Space != "" {
		return nil, controlError("unsupported job XML root")
	}
	return root, nil
}

func (n *adminJobNode) matches(name string) []*adminJobNode {
	var out []*adminJobNode
	if n != nil {
		for _, c := range n.children {
			if c.name.Space == "" && c.name.Local == name {
				out = append(out, c)
			}
		}
	}
	return out
}

func (n *adminJobNode) one(path ...string) *adminJobNode {
	for _, key := range path {
		children := n.matches(key)
		if len(children) != 1 {
			return nil
		}
		n = children[0]
	}
	return n
}

func (n *adminJobNode) attr(name string) string {
	if n != nil {
		for _, a := range n.attrs {
			if a.Name.Space == "" && a.Name.Local == name {
				return a.Value
			}
		}
	}
	return ""
}

func jobXMLText(value string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

func replaceAdminJobNode(data []byte, n *adminJobNode, fragment string, appendChild bool) ([]byte, error) {
	if n == nil || (!appendChild && len(n.children) != 0) || (appendChild && strings.TrimSpace(n.value) != "") {
		return nil, controlError("configuration target absent, ambiguous or not a supported XML element")
	}
	start, end := n.openEnd, n.closeStart
	if appendChild {
		start = end
	}
	// encoding/xml emits a synthetic close token for a self-closing element.
	if n.closeStart == n.end {
		start, end = n.start, n.end
		open := string(data[n.start:n.openEnd])
		if !strings.HasSuffix(open, "/>") {
			return nil, controlError("unsupported XML closing token")
		}
		fragment = strings.TrimSuffix(open, "/>") + ">" + fragment + "</" + n.name.Local + ">"
	}
	out := make([]byte, 0, len(data)+len(fragment))
	out = append(out, data[:start]...)
	out = append(out, fragment...)
	out = append(out, data[end:]...)
	if err := ValidateConfigXML(out); err != nil {
		return nil, err
	}
	return out, nil
}

// Append within a unique known path, constructing absent intermediate elements.
func appendAdminJobXML(data []byte, root *adminJobNode, path []string, fragment string) ([]byte, error) {
	for i, key := range path {
		children := root.matches(key)
		if len(children) > 1 {
			return nil, controlError("ambiguous configuration container")
		}
		if len(children) == 0 {
			for j := len(path) - 1; j >= i; j-- {
				fragment = "<" + path[j] + ">" + fragment + "</" + path[j] + ">"
			}
			break
		}
		root = children[0]
	}
	return replaceAdminJobNode(data, root, fragment, true)
}

func validAdminBranch(branch string) bool {
	return scmBranchPath.MatchString(branch) && len(branch) <= 255 && !strings.Contains(branch, "..") && !strings.HasSuffix(branch, ".") && !strings.HasSuffix(branch, ".lock") && !strings.Contains(branch, ".lock/")
}

func validAdminScript(script string) bool {
	return fs.ValidPath(script) && script != "." && len(script) <= 1024 && !strings.ContainsAny(script, `\:`) && !strings.ContainsFunc(script, unicode.IsControl)
}

func patchAdminJobConfig(data []byte, p AdminRequest) ([]byte, error) {
	root, err := parseAdminJobXML(data)
	if err != nil {
		return nil, err
	}
	if root.name.Local != "project" && root.name.Local != "flow-definition" && root.name.Local != jobMultibranchClass {
		return nil, controlError("job class does not support this patch")
	}
	value, ok := p["value"]
	if !ok || !utf8.ValidString(value) || strings.ContainsFunc(value, func(r rune) bool { return (r < 32 && r != 9 && r != 10 && r != 13) || r == 0xfffe || r == 0xffff }) {
		return nil, controlError("patch requires valid XML text")
	}
	if bytes.Contains(data, []byte("********")) {
		return nil, controlError("configuration contains a possible masked secret; full configure access required")
	}
	if root.one("properties", "jenkins.branch.BranchJobProperty") != nil {
		return nil, controlError("managed branch jobs must be configured at their parent")
	}
	if p["intent"] != "parameter-default" && p["intent"] != "parameter-add" && p["name"] != "" {
		return nil, controlError("name applies only to parameter intents")
	}
	var target *adminJobNode
	switch p["intent"] {
	case "scm-branch":
		if !validAdminBranch(value) {
			return nil, controlError("literal Git branch required")
		}
		scm := root.one("scm")
		if root.name.Local == "flow-definition" && root.one("definition").attr("class") == jobSCMDefinition {
			scm = root.one("definition", "scm")
		}
		if root.name.Local == jobMultibranchClass {
			source := root.one("sources", "data", "jenkins.branch.BranchSource", "source")
			if source.attr("class") != "jenkins.plugins.git.GitSCMSource" {
				return nil, controlError("unsupported multibranch SCM")
			}
			target = source.one("traits", "jenkins.scm.impl.trait.WildcardSCMHeadFilterTrait", "includes")
		} else if scm.attr("class") == "hudson.plugins.git.GitSCM" {
			target = scm.one("branches", "hudson.plugins.git.BranchSpec", "name")
			value = "refs/heads/" + value
		}
	case "scm-script":
		if !validAdminScript(value) {
			return nil, controlError("repository-relative script required")
		}
		if root.one("definition").attr("class") == jobSCMDefinition {
			target = root.one("definition", "scriptPath")
		}
		if root.one("factory").attr("class") == "org.jenkinsci.plugins.workflow.multibranch.WorkflowBranchProjectFactory" {
			target = root.one("factory", "scriptPath")
		}
	case "inline-script":
		if root.one("definition").attr("class") == jobInlineDefinition {
			target = root.one("definition", "script")
		}
	case "parameter-default", "parameter-add":
		if root.name.Local == jobMultibranchClass {
			return nil, controlError("branch parameters are configured by the Jenkinsfile")
		}
		name := p["name"]
		if name == "" || len(name) > 128 || strings.ContainsFunc(name, unicode.IsControl) {
			return nil, controlError("parameter name required")
		}
		path := []string{"properties", jobParameterProperty, "parameterDefinitions"}
		definitions := root.one(path...)
		var matching []*adminJobNode
		if definitions != nil {
			for _, d := range definitions.children {
				if n := d.one("name"); n != nil && n.value == name {
					matching = append(matching, d)
				}
			}
		}
		if p["intent"] == "parameter-add" {
			if len(matching) != 0 {
				return nil, controlError("parameter already exists")
			}
			return appendAdminJobXML(data, root, path, "<hudson.model.StringParameterDefinition><name>"+jobXMLText(name)+"</name><defaultValue>"+jobXMLText(value)+"</defaultValue><trim>false</trim></hudson.model.StringParameterDefinition>")
		}
		if len(matching) != 1 {
			return nil, controlError("parameter missing or ambiguous")
		}
		d := matching[0]
		switch d.name.Local {
		case "hudson.model.StringParameterDefinition", "hudson.model.TextParameterDefinition":
		case "hudson.model.BooleanParameterDefinition":
			if value != "true" && value != "false" {
				return nil, controlError("boolean parameter requires true or false")
			}
		default:
			return nil, controlError("unsupported parameter type")
		}
		target = d.one("defaultValue")
	case "schedule", "parameterized-schedule":
		if root.name.Local == jobMultibranchClass {
			return nil, controlError("build triggers are configured on standalone jobs")
		}
		tag, field := jobTimerTrigger, "spec"
		if p["intent"] == "parameterized-schedule" {
			tag, field = jobParameterizedTrigger, "parameterizedSpecification"
		}
		path := []string{"triggers"}
		if root.name.Local == "flow-definition" {
			path = []string{"properties", jobPipelineTriggers, "triggers"}
		}
		triggers := root.one(path...)
		found := triggers.matches(tag)
		if len(found) > 1 {
			return nil, controlError("ambiguous timer trigger")
		}
		if len(found) == 0 {
			if value == "" {
				return nil, controlError("cannot clear a missing trigger")
			}
			fragment := "<" + tag + "><" + field + ">" + jobXMLText(value) + "</" + field + "></" + tag + ">"
			if tag == jobParameterizedTrigger {
				fragment = "<" + tag + "><spec></spec><" + field + ">" + jobXMLText(value) + "</" + field + "></" + tag + ">"
			}
			return appendAdminJobXML(data, root, path, fragment)
		}
		target = found[0].one(field)
	case "retention-builds", "retention-days":
		n, err := strconv.Atoi(value)
		if err != nil || n < -1 || n > 1000000 {
			return nil, controlError("retention must be -1 or an integer from 0 to 1000000")
		}
		if root.name.Local == jobMultibranchClass {
			return nil, controlError("multibranch orphan management uses a different strategy")
		}
		field := "daysToKeep"
		if p["intent"] == "retention-builds" {
			field = "numToKeep"
		}
		target = root.one("logRotator", field)
		strategy := root.one("properties", "jenkins.model.BuildDiscarderProperty", "strategy")
		if strategy != nil {
			if strategy.attr("class") != "hudson.tasks.LogRotator" || target != nil {
				return nil, controlError("unsupported or ambiguous retention strategy")
			}
			target = strategy.one(field)
		}
		if target == nil && len(root.matches("logRotator")) == 0 && len(root.one("properties").matches("jenkins.model.BuildDiscarderProperty")) == 0 {
			days, builds := "-1", "-1"
			if field == "daysToKeep" {
				days = value
			} else {
				builds = value
			}
			fragment := "<jenkins.model.BuildDiscarderProperty><strategy class=\"hudson.tasks.LogRotator\"><daysToKeep>" + days + "</daysToKeep><numToKeep>" + builds + "</numToKeep><artifactDaysToKeep>-1</artifactDaysToKeep><artifactNumToKeep>-1</artifactNumToKeep></strategy></jenkins.model.BuildDiscarderProperty>"
			return appendAdminJobXML(data, root, []string{"properties"}, fragment)
		}
	case "copy-artifact-allow", "copy-artifact-revoke":
		const tag = "hudson.plugins.copyartifact.CopyArtifactPermissionProperty"
		name := strings.TrimSuffix(value, "/*")
		if _, err := adminJobPath(name); err != nil || !strings.Contains(name, "/") || strings.ContainsAny(name, ",*") || strings.TrimSpace(name) != name || root.name.Local == jobMultibranchClass {
			return nil, controlError("expected a specific consumer or nested folder wildcard")
		}
		path := []string{"properties", tag, "projectNameList"}
		list := root.one(path...)
		if list != nil {
			for _, entry := range list.children {
				if entry.name.Local != "string" || len(entry.children) > 0 {
					return nil, controlError("unsupported allowlist format")
				}
				if entry.value == value && p["intent"] == "copy-artifact-revoke" {
					out := append(append([]byte{}, data[:entry.start]...), data[entry.end:]...)
					return out, ValidateConfigXML(out)
				}
				if entry.value == value {
					return nil, controlError("consumer already allowed")
				}
			}
		}
		if p["intent"] == "copy-artifact-revoke" {
			return nil, controlError("consumer absent")
		}
		return appendAdminJobXML(data, root, path, "<string>"+jobXMLText(value)+"</string>")
	case "copy-artifact-project":
		if _, err := adminJobPath(value); err != nil {
			return nil, controlError("CopyArtifact requires a canonical source job")
		}
		target = root.one("builders", "hudson.plugins.copyartifact.CopyArtifact", "project")
	default:
		return nil, controlError("unsupported job patch intent")
	}
	return replaceAdminJobNode(data, target, jobXMLText(value), false)
}

func jobConfigRootForClass(class string) string {
	switch class {
	case jobFolderClass, jobMultibranchClass:
		return class
	case jobFreestyleClass:
		return "project"
	case jobPipelineClass:
		return "flow-definition"
	}
	return ""
}

func adminJobConfigHash(data []byte) (string, error) {
	digest, err := ConfigurationSHA256(data)
	if err != nil {
		return "", fmt.Errorf("could not fingerprint job configuration")
	}
	return digest, nil
}
