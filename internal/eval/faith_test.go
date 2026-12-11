package eval_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/eval"
	"github.com/rbalukja15/k8s-doctor/internal/llm"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

// scriptedClient answers faithfully, except that every third finding call
// names the wrong finding, every fifth fails at the provider, and every
// second group narrative cites a group that was not asked about.
type scriptedClient struct{ calls, groupCalls atomic.Int32 }

func (c *scriptedClient) Explain(_ context.Context, p llm.Prompt) (string, error) {
	if p.Group != nil {
		if c.groupCalls.Add(1)%2 == 0 {
			return `{"group_id":"G-000000000000","narrative":"x"}`, nil
		}
		return `{"group_id":"` + p.Group.ID + `","narrative":"Grounded."}`, nil
	}
	n := c.calls.Add(1)
	switch {
	case n%5 == 0:
		return "", errors.New("llm provider returned 503 Service Unavailable")
	case n%3 == 0:
		return `{"finding_id":"not-this-one","explanation":"x"}`, nil
	}
	return `{"finding_id":"` + p.Finding.ID + `","explanation":"Grounded."}`, nil
}

func TestRunFaithfulness(t *testing.T) {
	client := &scriptedClient{}
	got, err := eval.RunFaithfulness(context.Background(), "../../fixtures", checks.Registry(), client, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	n := int(client.calls.Load())
	if got.Findings != n || n == 0 {
		t.Fatalf("findings %d, provider calls %d", got.Findings, n)
	}
	wantErrors := n / 5
	wantRejected := n/3 - n/15
	if got.Errors != wantErrors || got.Rejected != wantRejected || got.Passed != n-wantErrors-wantRejected {
		t.Fatalf("got %+v, want %d errors and %d rejected of %d", got, wantErrors, wantRejected, n)
	}
	if want := float64(got.Passed) / float64(got.Passed+got.Rejected); got.PassRate != want {
		t.Errorf("pass rate %v, want %v", got.PassRate, want)
	}
	g := int(client.groupCalls.Load())
	if g == 0 || got.Groups.Groups != g || got.Groups.Rejected != g/2 || got.Groups.Passed != g-g/2 {
		t.Errorf("groups %+v, %d narrative calls", got.Groups, g)
	}
	if len(got.Rejections) != got.Rejected+got.Groups.Rejected || got.Rejections[0].Fixture == "" || !strings.Contains(got.Rejections[0].Reason, "not-this-one") {
		t.Errorf("rejections %+v", got.Rejections)
	}
	var buf bytes.Buffer
	if err := got.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Faithfulness: ") || !strings.Contains(buf.String(), "Group narratives: ") {
		t.Errorf("text output:\n%s", buf.String())
	}
}
