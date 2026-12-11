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

// scriptedClient answers faithfully, except that every third call names
// the wrong finding and every fifth call fails at the provider.
type scriptedClient struct{ calls atomic.Int32 }

func (c *scriptedClient) Explain(_ context.Context, p llm.Prompt) (string, error) {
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
	if len(got.Rejections) != got.Rejected || got.Rejections[0].Fixture == "" || !strings.Contains(got.Rejections[0].Reason, "not-this-one") {
		t.Errorf("rejections %+v", got.Rejections)
	}
	var buf bytes.Buffer
	if err := got.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Faithfulness: ") || !strings.Contains(buf.String(), "pass rate") {
		t.Errorf("text output:\n%s", buf.String())
	}
}
