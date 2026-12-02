package gateway

import (
	"errors"
	"net"

	"gemrelay/internal/config"
	"gemrelay/internal/gemini"
)

var errUpstreamFailureReply = errors.New("upstream returned a structured failure reply")

func generationRetryAllowed(err error) bool {
	if config.Runtime().RetryOnTimeout {
		return true
	}
	var timeout net.Error
	return !errors.As(err, &timeout) || !timeout.Timeout()
}

func modelViolation(mc gemini.ModelConfig, requested, actual string) error {
	bad, want := gemini.ModelConfigDowngraded(mc, actual)
	if !bad {
		return nil
	}
	return &ModelDowngradeError{Requested: requested, Actual: actual, Expected: want}
}

type generationStream struct {
	mc                   gemini.ModelConfig
	strict               bool
	text, reasoning      gemini.DeltaTracker
	onDelta, onReasoning func(string)
}

func (s *generationStream) line(line string) error {
	frame := gemini.ParseStreamFrame(line)
	if frame.IsFailureReply() {
		return errUpstreamFailureReply
	}
	if s.strict {
		for _, actual := range gemini.ExtractUpstreamModels(line) {
			if err := modelViolation(s.mc, s.mc.Desc, actual); err != nil {
				return err
			}
		}
	}
	if s.onReasoning != nil {
		if d := s.reasoning.Push(frame.Reasoning()); d != "" {
			s.onReasoning(d)
		}
	}
	if s.onDelta != nil {
		for _, text := range frame.RenderedTexts(false) {
			if d := s.text.Push(text); d != "" {
				s.onDelta(d)
			}
		}
	}
	return nil
}
