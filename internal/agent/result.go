package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

type Status string

const (
	Completed Status = "completed"
	Failed    Status = "failed"
	NeedsUser Status = "needs_user"
	Unknown   Status = "unknown"
	Canceled  Status = "canceled"
)

// Outcome is the result classified by an Agent adapter.
type Outcome struct {
	Status    Status   // Adapter outcome category.
	Summary   string   // Result summary returned by the Agent.
	Artifacts []string // Artifact paths returned by the Agent.
	Reason    string   // Adapter reason for an incomplete or failed result.
}

const resultSchema = `{
  "type": "object",
  "properties": {
    "status": {"type":"string","enum":["completed","failed","needs_user"]},
    "summary": {"type":"string"},
    "artifacts": {"type":"array","items":{"type":"string"}}
  },
  "required": ["status","summary","artifacts"],
  "additionalProperties": false
}`

const resultInstructions = "\n\nWhen the task ends, return only a JSON object matching this schema, without Markdown. " +
	"Put the task result in a non-empty summary and use an empty artifacts array if there are no artifacts:\n" + resultSchema

func writeSchema(runner string) (string, Outcome) {
	schema, err := os.CreateTemp("", "agent-wake-"+runner+"-schema-*.json")
	if err != nil {
		return "", setupFailure(err, "schema_create_failed")
	}
	_, writeErr := schema.WriteString(resultSchema)
	if err := errors.Join(writeErr, schema.Close()); err != nil {
		os.Remove(schema.Name())
		return "", setupFailure(err, "schema_write_failed")
	}
	return schema.Name(), Outcome{}
}

func outcome(status Status, reason string) Outcome {
	return Outcome{Status: status, Reason: reason}
}

func interruption(ctx context.Context) (Outcome, bool) {
	switch ctx.Err() {
	case context.Canceled:
		return outcome(Canceled, "canceled"), true
	case context.DeadlineExceeded:
		return outcome(Failed, "deadline_exceeded"), true
	default:
		return Outcome{}, false
	}
}

func scanEvents(data []byte, visit func([]byte) bool) bool {
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(nil, len(data)+1)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) != 0 && !visit(line) {
			return false
		}
	}
	return scan.Err() == nil
}

// turnEvents summarizes the stream events used to verify a turn.
type turnEvents struct {
	terminal string   // Final turn event type.
	message  string   // Last Agent message before the terminal event.
	sawError bool     // Whether the stream reported a top-level error.
	errors   []string // Decoded error messages used to classify failure.
}

// readEvents collects terminal state and rejects truncated or contradictory streams.
func readEvents(data []byte) (turnEvents, bool) {
	var events turnEvents
	valid := scanEvents(data, func(line []byte) bool {
		var event struct {
			Type    string          `json:"type"`
			Message json.RawMessage `json:"message"`
			Error   json.RawMessage `json:"error"`
			Item    struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal(line, &event) != nil || event.Type == "" {
			return false
		}
		switch event.Type {
		case "error":
			events.sawError = true
			var msg string
			if json.Unmarshal(event.Message, &msg) == nil {
				events.errors = append(events.errors, msg)
			}
		case "turn.completed", "turn.failed":
			if events.terminal != "" {
				return false
			}
			events.terminal = event.Type
			if event.Type == "turn.failed" {
				var failure struct{ Message string }
				if json.Unmarshal(event.Error, &failure) == nil {
					events.errors = append(events.errors, failure.Message)
				}
			}
		case "item.completed":
			if event.Item.Type == "agent_message" {
				if events.terminal != "" {
					return false
				}
				// Earlier agent messages may be progress updates; use the last one before the terminal event.
				events.message = event.Item.Text
			}
		}
		return true
	})
	return events, valid
}

// readResult validates the Agent's structured payload before accepting it.
func readResult(message, invalidReason string) Outcome {
	bad := outcome(Failed, invalidReason)
	// result uses pointers to distinguish null artifact entries from strings.
	var result struct {
		Status    Status    `json:"status"`
		Summary   string    `json:"summary"`
		Artifacts []*string `json:"artifacts"`
	}
	dec := json.NewDecoder(strings.NewReader(message))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return bad
	}
	switch result.Status {
	case Completed, Failed, NeedsUser:
	default:
		return bad
	}
	if strings.TrimSpace(result.Summary) == "" || result.Artifacts == nil {
		return bad
	}
	artifacts := make([]string, 0, len(result.Artifacts))
	for _, entry := range result.Artifacts {
		if entry == nil {
			return bad
		}
		artifacts = append(artifacts, *entry)
	}
	return Outcome{Status: result.Status, Summary: result.Summary, Artifacts: artifacts}
}
