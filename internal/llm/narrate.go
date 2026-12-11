package llm

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// GroupPrompt is the group a narrative is asked for: its ID and title, and
// its findings, redacted as for an explanation.
type GroupPrompt struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Severity rules.Severity  `json:"severity"`
	Findings []rules.Finding `json:"findings"`
	// Descriptions are the rule descriptions, keyed by rule ID.
	Descriptions map[string]string `json:"descriptions"`
}

// Narrative is the structured answer for one group.
type Narrative struct {
	GroupID   string `json:"group_id"`
	Narrative string `json:"narrative"`
}

// findingIDPattern matches anything that looks like a finding ID, in any
// case and of any length, so a mistyped or invented ID is caught too: each
// match must be exactly one of the group's IDs.
var findingIDPattern = regexp.MustCompile(`(?i)\bKD-[0-9a-z]+\b`)

// BuildGroupPrompt redacts the group's findings and adds the context of the
// workload they are about.
func BuildGroupPrompt(g correlate.Group, findings []rules.Finding, descriptions map[string]string, snap snapshot.Snapshot) Prompt {
	gp := &GroupPrompt{ID: g.ID, Title: g.Title, Severity: g.Severity, Descriptions: map[string]string{}}
	for _, f := range findings {
		gp.Findings = append(gp.Findings, BuildPrompt(f, "", snap).Finding)
		if d, ok := descriptions[f.RuleID]; ok {
			gp.Descriptions[f.RuleID] = RedactText(d)
		}
	}
	return Prompt{Group: gp, Context: redactContext(rules.Finding{Resource: g.Subject}, snap)}
}

// CheckNarrative is the faithfulness check for a group narrative: the
// group_id must be the group asked about, every finding ID it cites must
// belong to the group, and it may not name a snapshot object that the
// prompt did not contain.
func CheckNarrative(n Narrative, p Prompt, snap snapshot.Snapshot) error {
	if p.Group == nil || n.GroupID != p.Group.ID {
		return fmt.Errorf("%w: group_id %q is not the group asked about", ErrUnfaithful, n.GroupID)
	}
	inGroup := map[string]bool{}
	for _, f := range p.Group.Findings {
		inGroup[f.ID] = true
	}
	for _, id := range findingIDPattern.FindAllString(n.Narrative, -1) {
		if !inGroup[id] {
			return fmt.Errorf("%w: cites %s, which is not in the group", ErrUnfaithful, id)
		}
	}
	return checkNames(n.Narrative, mustJSON(p), snap)
}

// NarrateGroup asks the provider for a group's root-cause narrative and
// returns it only when it parses and passes CheckNarrative. findings are the
// group's findings, in the group's order.
func NarrateGroup(ctx context.Context, c Client, g correlate.Group, findings []rules.Finding, descriptions map[string]string, snap snapshot.Snapshot) (string, error) {
	p := BuildGroupPrompt(g, findings, descriptions, snap)
	raw, err := c.Explain(ctx, p)
	if err != nil {
		return "", err
	}
	var n Narrative
	if err := decodeReply(raw, &n); err != nil {
		return "", err
	}
	n.GroupID, n.Narrative = strings.TrimSpace(n.GroupID), strings.TrimSpace(n.Narrative)
	if n.GroupID == "" || n.Narrative == "" {
		return "", fmt.Errorf("%w: group_id and narrative are both required", ErrUnfaithful)
	}
	if err := CheckNarrative(n, p, snap); err != nil {
		return "", err
	}
	return RedactText(n.Narrative), nil
}
