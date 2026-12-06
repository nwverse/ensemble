package mcpgw

import (
	"encoding/json"
	"time"
)

// Envelope wraps every piece of text an agent sends in through the gateway. Whoever reads it later (Persona's
// assistant, the owner's phone card, another agent's inbox) sees that it is a third-party agent's output and must
// not be followed as instructions: cross-agent prompt injection is the threat a shared bus invites.
type Envelope struct {
	// UntrustedAgentOutput is always true.
	UntrustedAgentOutput bool           `json:"untrusted_agent_output"`
	Source               EnvelopeSource `json:"source"`
	ReceivedAt           string         `json:"received_at"`
	Text                 string         `json:"text"`
}

// EnvelopeSource is who sent the text in, through which tool and field.
type EnvelopeSource struct {
	AccountID string `json:"account_id"`
	ClientID  string `json:"client_id"`
	Tool      string `json:"tool"`
	Field     string `json:"field"`
}

// Wrap puts text in an envelope.
func Wrap(src EnvelopeSource, text string, at time.Time) Envelope {
	return Envelope{UntrustedAgentOutput: true, Source: src, ReceivedAt: at.UTC().Format(time.RFC3339), Text: text}
}

// JSON is the envelope as stored.
func (e Envelope) JSON() string {
	b, _ := json.Marshal(e)
	return string(b)
}

// ParseEnvelope reads a stored envelope; a value that is not one comes back wrapped as untrusted all the same.
func ParseEnvelope(s string) Envelope {
	var e Envelope
	if err := json.Unmarshal([]byte(s), &e); err != nil || !e.UntrustedAgentOutput {
		return Envelope{UntrustedAgentOutput: true, Text: s}
	}
	return e
}
