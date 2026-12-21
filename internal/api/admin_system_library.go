package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const systemFolderRoot = "com.cloudbees.hudson.plugins.folder.Folder"
const systemLibraryPath = systemFolderRoot + "/" + "properties/org.jenkinsci.plugins.workflow.libs.FolderLibraries/libraries/org.jenkinsci.plugins.workflow.libs.LibraryConfiguration"

var systemLibraryVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,255}$`)

type systemLibrary struct {
	Name                     string `json:"name"`
	DefaultVersion           string `json:"defaultVersion"`
	Implicit                 bool   `json:"implicit"`
	AllowVersionOverride     bool   `json:"allowVersionOverride"`
	versionStart, versionEnd int64
}

func systemLibraries(xmlData []byte) ([]systemLibrary, error) {
	decoder := configXMLDecoder(xmlData)
	// configXMLDecoder preserves declaration length when normalizing XML 1.1.
	var bomOffset int64
	if bytes.HasPrefix(xmlData, []byte{0xef, 0xbb, 0xbf}) {
		bomOffset = 3
	}
	libraries := []systemLibrary{}
	var stack []string
	var current *systemLibrary
	var nameCount, versionCount int
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("folder XML unavailable or malformed")
		}
		switch value := token.(type) {
		case xml.StartElement:
			stack = append(stack, value.Name.Local)
			path := strings.Join(stack, "/")
			if len(stack) == 1 && value.Name.Local != systemFolderRoot {
				return nil, fmt.Errorf("target is not a standard Jenkins folder")
			}
			if path == systemLibraryPath {
				current = &systemLibrary{}
				nameCount, versionCount = 0, 0
			}
			if current == nil || !strings.HasPrefix(path, systemLibraryPath+"/") || len(stack) != 6 {
				continue
			}
			switch value.Name.Local {
			case "name", "defaultVersion", "implicit", "allowVersionOverride":
				start := decoder.InputOffset() + bomOffset
				var text string
				if err := decoder.DecodeElement(&text, &value); err != nil {
					return nil, fmt.Errorf("invalid library metadata")
				}
				stop := decoder.InputOffset() + bomOffset - int64(len(value.Name.Local)+3)
				switch value.Name.Local {
				case "name":
					current.Name = text
					nameCount++
				case "defaultVersion":
					current.DefaultVersion = text
					current.versionStart = start
					current.versionEnd = stop
					versionCount++
				case "implicit":
					current.Implicit = text == "true"
				case "allowVersionOverride":
					current.AllowVersionOverride = text == "true"
				}
				stack = stack[:len(stack)-1]
			}
		case xml.EndElement:
			if strings.Join(stack, "/") == systemLibraryPath {
				if current.Name == "" || nameCount != 1 || versionCount > 1 {
					return nil, fmt.Errorf("ambiguous library metadata")
				}
				libraries = append(libraries, *current)
				current = nil
			}
			stack = stack[:len(stack)-1]
		}
	}
	for i := range libraries {
		if !adminSystemID.MatchString(libraries[i].Name) {
			return nil, fmt.Errorf("unsupported library name")
		}
		if libraries[i].DefaultVersion != "" && !systemLibraryVersion.MatchString(libraries[i].DefaultVersion) {
			libraries[i].DefaultVersion = "[masked]"
		}
	}
	return libraries, nil
}

func (c *Client) adminSystemLibraries(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	if action == "libraries" {
		if err := p.Only("folder"); err != nil {
			return nil, err
		}
	} else if err := p.Only("folder", "library", "version"); err != nil {
		return nil, err
	}
	folder := p["folder"]
	if folder == "" && action == "libraries" {
		return &AdminPlan{Data: AdminResult{"available": false, "reason": "Global Library descriptors do not export a read-only JSON inventory. Supply a standard folder path for folder-scoped inventory."}}, nil
	}
	if _, err := adminJobPath(folder); err != nil {
		return nil, err
	}
	raw, err := c.GetJobConfig(ctx, folder)
	if err != nil {
		return nil, err
	}
	libraries, err := systemLibraries(raw)
	if err != nil {
		return nil, err
	}
	if action == "libraries" {
		return &AdminPlan{Data: AdminResult{"folder": folder, "libraries": libraries}}, nil
	}
	name, version := p["library"], p["version"]
	if !adminSystemID.MatchString(name) || !systemLibraryVersion.MatchString(version) || strings.Contains(version, "..") || strings.Contains(version, "//") || strings.HasSuffix(version, "/") {
		return nil, fmt.Errorf("invalid library name or version")
	}
	var target *systemLibrary
	for i := range libraries {
		if libraries[i].Name == name {
			if target != nil {
				return nil, fmt.Errorf("duplicate library name")
			}
			target = &libraries[i]
		}
	}
	if target == nil || target.versionStart <= 0 || target.versionEnd < target.versionStart {
		return nil, fmt.Errorf("library with an existing defaultVersion element required")
	}
	if target.DefaultVersion == version {
		return nil, fmt.Errorf("library already at requested default version")
	}
	start, end := target.versionStart, target.versionEnd
	// Refuse mixed XML, unexpected closing syntax and self-closing elements.
	if !bytes.HasPrefix(raw[end:], []byte("</defaultVersion>")) || bytes.Contains(raw[start:end], []byte("<")) {
		return nil, fmt.Errorf("library version element is not plain text")
	}
	patched := append([]byte(nil), raw[:start]...)
	patched = append(patched, []byte(version)...)
	patched = append(patched, raw[end:]...)
	expected := sha256.Sum256(raw)
	return &AdminPlan{Data: AdminResult{"folder": folder, "library": name, "version": target.DefaultVersion, "desiredVersion": version, "configSHA256": fmt.Sprintf("%x", expected)},
		Apply: func() (AdminResult, error) {
			current, err := c.GetJobConfig(ctx, folder)
			if err != nil {
				return nil, err
			}
			if sha256.Sum256(current) != expected {
				return nil, fmt.Errorf("folder configuration changed before submission")
			}
			if err := c.UpdateJobConfig(ctx, folder, patched); err != nil {
				return nil, err
			}
			result := AdminResult{"state": "needs_reconciliation", "verified": false}
			actual, err := c.GetJobConfig(ctx, folder)
			if err == nil {
				rows, err := systemLibraries(actual)
				if err == nil {
					for _, row := range rows {
						if row.Name == name && row.DefaultVersion == version {
							result["verified"] = true
							result["state"] = "verified"
							result["version"] = version
							break
						}
					}
				}
			}
			return result, nil
		}}, nil
}
