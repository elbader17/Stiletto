package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
)

type Recording map[string]string

func LoadRecording(path string) (Recording, error) {
	data, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	var calls []struct{ Prompt, Reply string }
	if e = json.Unmarshal(data, &calls); e != nil {
		return nil, e
	}
	r := Recording{}
	for _, call := range calls {
		if call.Prompt == "" || call.Reply == "" {
			return nil, fmt.Errorf("invalid authoring recording")
		}
		r[call.Prompt] = call.Reply
	}
	return r, nil
}
func (r Recording) Propose(_ context.Context, prompt string) (string, error) {
	reply, ok := r[prompt]
	if !ok {
		return "", fmt.Errorf("recording has no response for this fixture and description")
	}
	return reply, nil
}
