package config

import "fmt"

const (
	StreamGenerateProtocol = "stream_generate"
	ProcessSessionProtocol = "process_session"
)

func ValidateWebChannel(protocol string, ackTimeoutMs, promptGapMs int) error {
	if protocol != StreamGenerateProtocol && protocol != ProcessSessionProtocol {
		return fmt.Errorf("single_turn_protocol must be stream_generate or process_session")
	}
	if ackTimeoutMs < 100 || ackTimeoutMs > 30000 {
		return fmt.Errorf("webchannel_ack_timeout_ms must be within [100, 30000]")
	}
	if promptGapMs < 0 || promptGapMs > 10000 {
		return fmt.Errorf("webchannel_prompt_gap_ms must be within [0, 10000]")
	}
	return nil
}
