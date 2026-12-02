package analyze

import (
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
)

func TestMaxModelCallsDefaultsToTheBuiltInCap(t *testing.T) {
	t.Cleanup(func() { SetMaxModelCalls(0) })
	if got, want := currentMaxModelCalls(), defaultMaxToolIterations+1; got != want {
		t.Fatalf("unset cap = %d, want %d", got, want)
	}
	SetMaxModelCalls(20)
	if got := currentMaxModelCalls(); got != 20 {
		t.Fatalf("set cap = %d, want 20", got)
	}
	SetMaxModelCalls(-1)
	if got, want := currentMaxModelCalls(), defaultMaxToolIterations+1; got != want {
		t.Fatalf("non-positive cap = %d, want %d", got, want)
	}
}

func TestModelWrapperReceivesLimits(t *testing.T) {
	t.Cleanup(func() { SetModelWrapper(nil) })
	base := &fakeChat{}
	if got := wrapModel(base, RunLimits{}); got != base {
		t.Fatal("model changed with no wrapper installed")
	}
	var seen RunLimits
	wrapped := &fakeChat{}
	SetModelWrapper(func(inner model.ToolCallingChatModel, limits RunLimits) model.ToolCallingChatModel {
		if inner != base {
			t.Fatal("wrapper did not receive the run's model")
		}
		seen = limits
		return wrapped
	})
	limits := RunLimits{MaxModelCalls: 12, ModelTimeout: time.Minute}
	if got := wrapModel(base, limits); got != wrapped {
		t.Fatal("installed wrapper was not applied")
	}
	if seen != limits {
		t.Fatalf("wrapper saw %+v, want %+v", seen, limits)
	}
}
