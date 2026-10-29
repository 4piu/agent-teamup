package claude

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestListModelsRetainsNativeEffortEvidence(t *testing.T) {
	s := newScriptedClaude(t)
	done := make(chan []ModelOption, 1)
	fail := make(chan error, 1)
	go func() { v, err := s.ListModels(testContext(t)); done <- v; fail <- err }()
	id, _ := s.next(t)
	s.answer(t, success(id, `{"models":[{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"]}]}`))
	rows := <-done
	if err := <-fail; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0].Efforts, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatal(rows)
	}
}

func TestApplyEffortUsesRecordedNativeFrameAndReadsBack(t *testing.T) {
	s := newScriptedClaude(t)
	done := make(chan setResult, 1)
	go func() { v, err := s.ApplyEffort(testContext(t), "high"); done <- setResult{v, err} }()
	id, request := s.next(t)
	if !reflect.DeepEqual(request, map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"effortLevel": "high"}}) {
		t.Fatal(request)
	}
	s.answer(t, emptySuccess(id))
	id, request = s.next(t)
	if request["subtype"] != "get_settings" {
		t.Fatal(request)
	}
	s.answer(t, success(id, `{"applied":{"model":"claude-opus-5-5","effort":"high"}}`))
	result := <-done
	if result.err != nil || result.applied.Effort == nil || *result.applied.Effort != "high" {
		t.Fatal(result)
	}
	s.none(t)
}

func TestApplyEffortBusyOrCancelledWritesNothing(t *testing.T) {
	for _, busy := range []bool{false, true} {
		s := newScriptedClaude(t)
		ctx, cancel := context.WithCancel(testContext(t))
		if busy {
			s.mu.Lock()
			s.nativeTurn = true
			s.mu.Unlock()
		} else {
			cancel()
		}
		_, err := s.ApplyEffort(ctx, "high")
		cancel()
		if err == nil {
			t.Fatal("accepted")
		}
		if busy && !errors.Is(err, ErrNotIdle) {
			t.Fatal(err)
		}
		s.none(t)
	}
}

func TestManagedModelFlagsClearEffortWithoutPrompt(t *testing.T) {
	s := newScriptedClaude(t)
	s.mu.Lock()
	s.managed = true
	s.initialized = false
	s.mu.Unlock()
	done := make(chan setResult, 1)
	go func() { v, err := s.ApplyModelSettings(testContext(t), "plain", nil); done <- setResult{v, err} }()
	id, request := s.next(t)
	if !reflect.DeepEqual(request, map[string]any{"subtype": "apply_flag_settings", "settings": map[string]any{"model": "plain", "effortLevel": nil}}) {
		t.Fatal(request)
	}
	s.answer(t, emptySuccess(id))
	id, request = s.next(t)
	if request["subtype"] != "get_settings" {
		t.Fatal(request)
	}
	s.answer(t, success(id, `{"applied":{"model":"plain","effort":null}}`))
	result := <-done
	if result.err != nil || result.applied.Model == nil || *result.applied.Model != "plain" || result.applied.Effort != nil {
		t.Fatal(result)
	}
	s.none(t)
}
