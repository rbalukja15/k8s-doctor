package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// ErrUnfaithful marks an explanation that the faithfulness check rejected.
// The caller falls back to the rule's static description.
var ErrUnfaithful = errors.New("unfaithful explanation")

// Explanation is the structured answer a provider must return for one
// finding.
type Explanation struct {
	FindingID   string `json:"finding_id"`
	Explanation string `json:"explanation"`
}

// codeFence matches a reply wrapped in a Markdown code block, which some
// models add even when asked for bare JSON.
var codeFence = regexp.MustCompile("(?s)^```[a-zA-Z]*\\s*(.*?)\\s*```$")

// ParseExplanation decodes a provider reply into an Explanation. Anything
// but one JSON object with both fields set is an error.
func ParseExplanation(raw string) (Explanation, error) {
	var e Explanation
	if err := decodeReply(raw, &e); err != nil {
		return Explanation{}, err
	}
	e.FindingID = strings.TrimSpace(e.FindingID)
	e.Explanation = strings.TrimSpace(e.Explanation)
	if e.FindingID == "" || e.Explanation == "" {
		return Explanation{}, fmt.Errorf("%w: finding_id and explanation are both required", ErrUnfaithful)
	}
	return e, nil
}

// decodeReply decodes a reply that must be exactly one JSON object, possibly
// inside a Markdown code fence.
func decodeReply(raw string, v any) error {
	raw = strings.TrimSpace(raw)
	if m := codeFence.FindStringSubmatch(raw); m != nil {
		raw = m[1]
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: reply is not the requested JSON object", ErrUnfaithful)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: reply has text after the JSON object", ErrUnfaithful)
	}
	return nil
}

// CheckFaithful is the mechanical faithfulness check. It rejects an
// explanation whose finding_id is not the finding it was asked about, and
// one that names an object from the snapshot that the prompt did not
// contain. It catches mix-ups with other objects in the snapshot; it does
// not catch a name the model invents, or a claim that is simply wrong.
//
// "Contained" means anywhere in the prompt text, image names and labels
// included. A neighbor called redis therefore passes when the finding's
// workload runs a redis image. The finding_id echo is required by the
// output format (#16); with one finding per prompt it mostly catches a
// model that ignored the format.
//
// Names are matched as whole words, case-sensitively, the way Kubernetes
// spells them. A resource called like an ordinary word ("cache") can make a
// sound explanation fail; the rule description then stands in, which is the
// safe side to err on.
func CheckFaithful(e Explanation, p Prompt, snap snapshot.Snapshot) error {
	if e.FindingID != p.Finding.ID {
		return fmt.Errorf("%w: finding_id %q is not the finding %q", ErrUnfaithful, e.FindingID, p.Finding.ID)
	}
	return checkNames(e.Explanation, mustJSON(p), snap)
}

// checkNames rejects text that names a namespaced snapshot object the
// prompt text shown does not contain.
func checkNames(text, shown string, snap snapshot.Snapshot) error {
	for _, name := range resourceNames(snap) {
		if mentions(text, name) && !mentions(shown, name) {
			return fmt.Errorf("%w: names %q, which is not part of the finding", ErrUnfaithful, name)
		}
	}
	return nil
}

// ExplainFinding asks the provider about one finding and returns the text
// only when it parses and passes the faithfulness check. A rejected answer
// returns an error wrapping ErrUnfaithful. The text is redacted last: done
// on the raw reply, redaction could eat the JSON's closing quote, and a name
// could hide from the check behind [REDACTED].
func ExplainFinding(ctx context.Context, c Client, f rules.Finding, description string, snap snapshot.Snapshot) (string, error) {
	p := BuildPrompt(f, description, snap)
	raw, err := c.Explain(ctx, p)
	if err != nil {
		return "", err
	}
	e, err := ParseExplanation(raw)
	if err != nil {
		return "", err
	}
	if err := CheckFaithful(e, p, snap); err != nil {
		return "", err
	}
	return RedactText(e.Explanation), nil
}

// resourceNames lists the name of every namespaced object in the snapshot,
// each once. Namespace names are left out: "default" is in nearly every
// cluster and nearly every piece of Kubernetes advice, and naming the
// wrong namespace is the least harmful mix-up.
func resourceNames(snap snapshot.Snapshot) []string {
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	s := snap.Spec
	for _, x := range s.Workloads {
		add(x.Name)
	}
	for _, x := range s.Services {
		add(x.Name)
	}
	for _, x := range s.PodDisruptionBudgets {
		add(x.Name)
	}
	for _, x := range s.HorizontalPodAutoscalers {
		add(x.Name)
	}
	for _, x := range s.ConfigMaps {
		add(x.Name)
	}
	for _, x := range s.Secrets {
		add(x.Name)
	}
	if snap.Runtime != nil {
		for _, x := range snap.Runtime.Pods {
			add(x.Name)
		}
		for _, x := range snap.Runtime.Events {
			add(x.InvolvedObject.Name)
		}
	}
	return names
}

// mentions reports whether name occurs in text as a whole word: not as part
// of a longer name such as web-canary for web.
func mentions(text, name string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], name)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(name)
		if !continuesName(text, start-1, -1) && !continuesName(text, end, 1) {
			return true
		}
		i = start + 1
	}
}

// continuesName reports whether the byte at i, next to a candidate match,
// makes it part of a longer name. A dot does only when another name byte
// follows it in the same direction (web.config, not "web."), so a name
// ending a sentence still counts.
func continuesName(text string, i, dir int) bool {
	if i < 0 || i >= len(text) {
		return false
	}
	if text[i] == '.' {
		j := i + dir
		return j >= 0 && j < len(text) && nameByte(text[j])
	}
	return nameByte(text[i])
}

// nameByte reports whether b can be part of a Kubernetes object name.
func nameByte(b byte) bool {
	return b == '-' || b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
