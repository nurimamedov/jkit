package api

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
)

// Script Security has no exported API for pending approvals. Its administrative
// page serves escaped script bodies alongside these stable request markers.
// Only count markers, never return HTML, signatures, script text or classpaths.
var scriptApprovalMarker = regexp.MustCompile(`<div\s+id=["']ps-(?:SHA512:)?[a-fA-F0-9]{40,128}["']`)
var signatureApprovalMarker = regexp.MustCompile(`<div\s+id=["']s-[a-fA-F0-9]{1,8}["']`)

func (c *Client) adminSystemScriptApprovals(ctx context.Context) (*AdminPlan, error) {
	page, err := c.adminRead(ctx, "/scriptApproval/", nil)
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(page, []byte("approvedScripts-clear")) || !bytes.Contains(page, []byte("approvedSignatures-clear")) {
		return nil, fmt.Errorf("plugin Script Security approval page layout unavailable")
	}
	scripts := len(scriptApprovalMarker.FindAllIndex(page, -1))
	signatures := len(signatureApprovalMarker.FindAllIndex(page, -1))
	if scripts == 0 && !bytes.Contains(page, []byte("No pending script approvals.")) || signatures == 0 && !bytes.Contains(page, []byte("No pending signature approvals.")) {
		return nil, fmt.Errorf("plugin Script Security pending state cannot be determined from this page layout")
	}
	return &AdminPlan{Data: AdminResult{"pendingScripts": scripts, "pendingSignatures": signatures, "pendingClasspathEntriesAvailable": false, "source": "scriptApproval HTML markers"}}, nil
}
