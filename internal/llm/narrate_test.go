package llm

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
)

func narrateSetup() (correlate.Group, []rules.Finding) {
	snap, f := explainSnap()
	g2 := f
	g2.RuleID, g2.ID, g2.FieldPath = "image-pull-policy-stale", "KD-00000000000000b2", "spec.template.spec.containers[name=app].imagePullPolicy"
	f.ID = "KD-00000000000000a1"
	fs := []rules.Finding{f, g2}
	gs := correlate.Groups(&snap, fs)
	return gs[0], fs
}

func TestNarrateGroup(t *testing.T) {
	snap, _ := explainSnap()
	g, fs := narrateSetup()
	desc := map[string]string{"image-tag-mutable": "Mutable tags drift."}
	ok := `{"group_id":"` + g.ID + `","narrative":"Both KD-00000000000000a1 and KD-00000000000000b2 come from web using latest. Pin a version first."}`
	text, err := NarrateGroup(context.Background(), replyClient(ok), g, fs, desc, snap)
	if err != nil || !strings.HasPrefix(text, "Both KD-00000000000000a1") {
		t.Fatalf("got %q, %v", text, err)
	}
	bad := map[string]string{
		"wrong group":      `{"group_id":"G-000000000000","narrative":"web uses latest."}`,
		"foreign finding":  `{"group_id":"` + g.ID + `","narrative":"See KD-ffffffffffffffff as well."}`,
		"upper-case id":    `{"group_id":"` + g.ID + `","narrative":"See KD-00000000000000A1 as well."}`,
		"mistyped id":      `{"group_id":"` + g.ID + `","narrative":"See KD-00000000000000a as well."}`,
		"lower-case kd":    `{"group_id":"` + g.ID + `","narrative":"See kd-zz as well."}`,
		"unshown workload": `{"group_id":"` + g.ID + `","narrative":"web and api both use latest."}`,
		"prose":            "web uses latest.",
		"no narrative":     `{"group_id":"` + g.ID + `","narrative":""}`,
	}
	for name, raw := range bad {
		if _, err := NarrateGroup(context.Background(), replyClient(raw), g, fs, desc, snap); !errors.Is(err, ErrUnfaithful) {
			t.Errorf("%s: err = %v, want ErrUnfaithful", name, err)
		}
	}
}

// TestGroupPromptShape checks a group prompt carries the group, not a
// finding, and gets the narrative instructions.
func TestGroupPromptShape(t *testing.T) {
	snap, _ := explainSnap()
	g, fs := narrateSetup()
	p := BuildGroupPrompt(g, fs, nil, snap)
	js := mustJSON(p)
	if strings.Contains(js, `"finding":`) || !strings.Contains(js, `"group":{"id":"`+g.ID) {
		t.Errorf("prompt JSON: %s", js)
	}
	if systemFor(p) != groupSystemMessage || systemFor(BuildPrompt(fs[0], "", snap)) != systemMessage {
		t.Error("wrong system message")
	}
}
