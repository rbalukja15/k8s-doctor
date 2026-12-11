package eval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/fixtures"
	"github.com/rbalukja15/k8s-doctor/internal/llm"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// Faithfulness is the result of asking an LLM to explain every finding the
// rule fixtures produce, and running the faithfulness check (#16) on each
// answer.
type Faithfulness struct {
	// Findings is how many findings were sent to the provider.
	Findings int `json:"findings"`
	// Passed answers parsed and passed the check; Rejected ones did not.
	Passed   int `json:"passed"`
	Rejected int `json:"rejected"`
	// Errors are provider failures (network, HTTP status), which say
	// nothing about faithfulness and are left out of the pass rate.
	Errors   int     `json:"errors"`
	PassRate float64 `json:"passRate"`
	// Groups scores the root-cause narratives (#17) the same way.
	Groups     GroupTally  `json:"groups"`
	Rejections []Rejection `json:"rejections"`
}

// GroupTally counts narrative answers for the root-cause groups.
type GroupTally struct {
	Groups   int     `json:"groups"`
	Passed   int     `json:"passed"`
	Rejected int     `json:"rejected"`
	Errors   int     `json:"errors"`
	PassRate float64 `json:"passRate"`
}

// Rejection is one answer the check refused, and why. For a group
// narrative, GroupID is set instead of FindingID and RuleID.
type Rejection struct {
	Fixture   string `json:"fixture"`
	FindingID string `json:"findingId,omitempty"`
	RuleID    string `json:"ruleId,omitempty"`
	GroupID   string `json:"groupId,omitempty"`
	Reason    string `json:"reason"`
}

// RunFaithfulness explains every finding of every rule fixture under root
// with client, one at a time, each within timeout.
func RunFaithfulness(ctx context.Context, root string, reg *rules.Registry, client llm.Client, timeout time.Duration) (*Faithfulness, error) {
	engine, err := rules.NewEngine(reg, nil)
	if err != nil {
		return nil, err
	}
	all, err := fixtures.Discover(root)
	if err != nil {
		return nil, err
	}
	res := &Faithfulness{Rejections: []Rejection{}}
	for _, fx := range all {
		snap, err := fx.Snapshot()
		if err != nil {
			return nil, fmt.Errorf("fixture %s: %w", fx.Name, err)
		}
		e, err := fx.Engine(reg, engine)
		if err != nil {
			return nil, err
		}
		findings := e.Run(snap).Findings
		for _, f := range findings {
			rule, ok := reg.Get(f.RuleID)
			if !ok {
				return nil, fmt.Errorf("fixture %s: rule %q is not registered", fx.Name, f.RuleID)
			}
			res.Findings++
			callCtx, cancel := context.WithTimeout(ctx, timeout)
			_, err := llm.ExplainFinding(callCtx, client, f, rule.Description(), *snap)
			cancel()
			switch {
			case err == nil:
				res.Passed++
			case errors.Is(err, llm.ErrUnfaithful):
				res.Rejected++
				res.Rejections = append(res.Rejections, Rejection{Fixture: fx.Name, FindingID: f.ID, RuleID: f.RuleID, Reason: err.Error()})
			default:
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				res.Errors++
			}
		}
		if err := res.narrate(ctx, fx.Name, reg, client, timeout, snap, findings); err != nil {
			return nil, err
		}
	}
	if judged := res.Groups.Passed + res.Groups.Rejected; judged > 0 {
		res.Groups.PassRate = float64(res.Groups.Passed) / float64(judged)
	}
	if judged := res.Passed + res.Rejected; judged > 0 {
		res.PassRate = float64(res.Passed) / float64(judged)
	}
	return res, nil
}

// narrate asks for a narrative for every root-cause group of one fixture.
func (res *Faithfulness) narrate(ctx context.Context, fixture string, reg *rules.Registry, client llm.Client, timeout time.Duration, snap *snapshot.Snapshot, findings []rules.Finding) error {
	byID := map[string]rules.Finding{}
	for _, f := range findings {
		byID[f.ID] = f
	}
	for _, g := range correlate.Groups(snap, findings) {
		fs := make([]rules.Finding, 0, len(g.FindingIDs))
		desc := map[string]string{}
		for _, id := range g.FindingIDs {
			f := byID[id]
			fs = append(fs, f)
			if rule, ok := reg.Get(f.RuleID); ok {
				desc[f.RuleID] = rule.Description()
			}
		}
		res.Groups.Groups++
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		_, err := llm.NarrateGroup(callCtx, client, g, fs, desc, *snap)
		cancel()
		switch {
		case err == nil:
			res.Groups.Passed++
		case errors.Is(err, llm.ErrUnfaithful):
			res.Groups.Rejected++
			res.Rejections = append(res.Rejections, Rejection{Fixture: fixture, GroupID: g.ID, Reason: err.Error()})
		default:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			res.Groups.Errors++
		}
	}
	return nil
}

// WriteText prints the pass rate, then each rejection.
func (f *Faithfulness) WriteText(w io.Writer) error {
	fmt.Fprintf(w, "Faithfulness: %.2f pass rate (%d passed, %d rejected of %d judged; %d provider errors, %d findings)\n",
		f.PassRate, f.Passed, f.Rejected, f.Passed+f.Rejected, f.Errors, f.Findings)
	fmt.Fprintf(w, "Group narratives: %.2f pass rate (%d passed, %d rejected of %d judged; %d provider errors, %d groups)\n",
		f.Groups.PassRate, f.Groups.Passed, f.Groups.Rejected, f.Groups.Passed+f.Groups.Rejected, f.Groups.Errors, f.Groups.Groups)
	for _, r := range f.Rejections {
		if r.GroupID != "" {
			fmt.Fprintf(w, "%s: group %s: %s\n", r.Fixture, r.GroupID, r.Reason)
			continue
		}
		fmt.Fprintf(w, "%s: %s %s: %s\n", r.Fixture, r.RuleID, r.FindingID, r.Reason)
	}
	_, err := fmt.Fprintln(w)
	return err
}
