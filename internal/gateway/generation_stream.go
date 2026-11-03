package gateway

import "gemrelay/internal/gemini"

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
	if s.strict {
		for _, actual := range gemini.ExtractUpstreamModels(line) {
			if err := modelViolation(s.mc, s.mc.Desc, actual); err != nil {
				return err
			}
		}
	}
	if s.onReasoning != nil {
		if d := s.reasoning.Push(gemini.ReasoningInLine(line)); d != "" {
			s.onReasoning(d)
		}
	}
	if s.onDelta != nil {
		for _, text := range gemini.TextsInLine(line) {
			if d := s.text.Push(text); d != "" {
				s.onDelta(d)
			}
		}
	}
	return nil
}
