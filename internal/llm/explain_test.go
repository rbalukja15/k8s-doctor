package llm

import (
	"context"
	"errors"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

type replyClient string

func (r replyClient) Explain(context.Context, Prompt) (string, error) { return string(r), nil }

// explainSnap holds two workloads in one namespace: the finding is about
// web, and api is a neighbor the model was never shown.
func explainSnap() (snapshot.Snapshot, rules.Finding) {
	snap := snapshot.Snapshot{
		Mode: snapshot.ModeManifest,
		Spec: snapshot.Spec{
			Namespaces: []snapshot.Namespace{{Name: "shop"}, {Name: "default"}},
			Workloads: []snapshot.Workload{
				{Kind: "Deployment", ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "web"}},
				{Kind: "Deployment", ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "api"}},
			},
			Services:   []snapshot.Service{{ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "payments-gateway"}}},
			Secrets:    []snapshot.ConfigRef{{ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "web-tls"}}},
			ConfigMaps: []snapshot.ConfigRef{{ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "web.config"}}},
		},
	}
	f := rules.Finding{
		ID: "abc123", RuleID: "image-tag-mutable", Severity: rules.SeverityMedium,
		Resource:  snapshot.ResourceRef{Kind: "Deployment", Namespace: "shop", Name: "web"},
		FieldPath: "spec.template.spec.containers[name=app].image",
		Message:   "container app uses mutable image ghcr.io/acme/web:latest",
		Evidence:  map[string]string{"container": "app", "image": "ghcr.io/acme/web:latest"},
	}
	return snap, f
}

func TestParseExplanation(t *testing.T) {
	good := map[string]string{
		"bare":   `{"finding_id":"abc123","explanation":"Pin the tag."}`,
		"fenced": "```json\n{\"finding_id\": \"abc123\", \"explanation\": \"Pin the tag.\"}\n```",
		"spaces": "  {\"finding_id\":\" abc123 \",\"explanation\":\" Pin the tag. \"}\n",
	}
	for name, raw := range good {
		e, err := ParseExplanation(raw)
		if err != nil || e.FindingID != "abc123" || e.Explanation != "Pin the tag." {
			t.Errorf("%s: got %+v, %v", name, e, err)
		}
	}
	bad := map[string]string{
		"prose":          "The image tag is mutable.",
		"no id":          `{"explanation":"Pin the tag."}`,
		"no text":        `{"finding_id":"abc123","explanation":"  "}`,
		"trailing brace": `{"finding_id":"abc123","explanation":"a"}}`,
		"two objects":    `{"finding_id":"abc123","explanation":"a"} {"finding_id":"x","explanation":"b"}`,
		"array":          `[{"finding_id":"abc123","explanation":"a"}]`,
	}
	for name, raw := range bad {
		if _, err := ParseExplanation(raw); !errors.Is(err, ErrUnfaithful) {
			t.Errorf("%s: err = %v, want ErrUnfaithful", name, err)
		}
	}
}

func TestCheckFaithful(t *testing.T) {
	snap, f := explainSnap()
	p := BuildPrompt(f, "Mutable tags drift.", snap)
	cases := []struct {
		name string
		e    Explanation
		ok   bool
	}{
		{"grounded", Explanation{"abc123", "Deployment web in shop runs container app from the latest tag, so pods can differ."}, true},
		{"sentence end", Explanation{"abc123", "This affects web."}, true},
		{"longer name is not web", Explanation{"abc123", "Nothing here is about web-canary."}, true},
		{"hidden dotted name", Explanation{"abc123", "Deployment web reads web.config at start."}, false},
		{"hostname starting with an unshown name", Explanation{"abc123", "Deployment web serves api.example.com."}, true},
		{"dotted name ends a sentence", Explanation{"abc123", "This is about web."}, true},
		{"namespace as a word", Explanation{"abc123", "By default, web pulls the image only once per node."}, true},
		{"wrong id", Explanation{"zzz", "Deployment web runs latest."}, false},
		{"other workload", Explanation{"abc123", "Deployment web and api both run latest."}, false},
		{"unshown service", Explanation{"abc123", "Traffic from payments-gateway will hit mixed versions."}, false},
		{"unshown secret", Explanation{"abc123", "Rotate web-tls as well."}, false},
	}
	for _, c := range cases {
		err := CheckFaithful(c.e, p, snap)
		if c.ok && err != nil {
			t.Errorf("%s: rejected: %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrUnfaithful) {
			t.Errorf("%s: err = %v, want ErrUnfaithful", c.name, err)
		}
	}
}

// TestCheckFaithfulAllowsWhatThePromptShows checks a name the prompt
// carries, here a Secret the workload references, may be named.
func TestCheckFaithfulAllowsWhatThePromptShows(t *testing.T) {
	snap, f := explainSnap()
	f.Evidence["volume"] = "web-tls"
	p := BuildPrompt(f, "", snap)
	if err := CheckFaithful(Explanation{"abc123", "It mounts web-tls."}, p, snap); err != nil {
		t.Errorf("rejected a name the prompt contains: %v", err)
	}
}

func TestExplainFinding(t *testing.T) {
	snap, f := explainSnap()
	text, err := ExplainFinding(context.Background(), replyClient(`{"finding_id":"abc123","explanation":"Pin web to a version."}`), f, "", snap)
	if err != nil || text != "Pin web to a version." {
		t.Fatalf("got %q, %v", text, err)
	}
	if _, err := ExplainFinding(context.Background(), replyClient(`{"finding_id":"abc123","explanation":"Also fix api."}`), f, "", snap); !errors.Is(err, ErrUnfaithful) {
		t.Errorf("unfaithful answer: err = %v", err)
	}
	if _, err := ExplainFinding(context.Background(), replyClient("plain prose"), f, "", snap); !errors.Is(err, ErrUnfaithful) {
		t.Errorf("unstructured answer: err = %v", err)
	}
}

// TestExplainFindingRedactsAfterChecking checks a credential-like phrase at
// the end of the text is redacted without breaking the JSON around it, and
// that the redacted text is what the report gets.
func TestExplainFindingRedactsAfterChecking(t *testing.T) {
	snap, f := explainSnap()
	text, err := ExplainFinding(context.Background(), replyClient(`{"finding_id":"abc123","explanation":"Pin web. Rotate the password: hunter2"}`), f, "", snap)
	if err != nil {
		t.Fatalf("a sound reply was rejected: %v", err)
	}
	if text != "Pin web. Rotate the password=[REDACTED]" {
		t.Errorf("text = %q", text)
	}
}
