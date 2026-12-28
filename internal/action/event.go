package action

import (
	"encoding/json"
	"fmt"
	"os"
)

// Event holds the parts of a GitHub webhook event the action uses. They only
// say what to look up: content always comes from the API.
type Event struct {
	Issue *struct {
		Number int `json:"number"`
	} `json:"issue"`
	Comment *struct {
		ID int64 `json:"id"`
	} `json:"comment"`
	WorkflowRun *struct {
		Event           string  `json:"event"`
		Actor           account `json:"actor"`
		TriggeringActor account `json:"triggering_actor"`
	} `json:"workflow_run"`
}

type account struct {
	Login string `json:"login"`
}

// ReadEvent reads the event that triggered the workflow.
func ReadEvent() (*Event, error) {
	path := os.Getenv("GITHUB_EVENT_PATH")
	if path == "" {
		return nil, fmt.Errorf("GITHUB_EVENT_PATH is not set")
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- set by the runner
	if err != nil {
		return nil, fmt.Errorf("failed to read the event file: %w", err)
	}
	var event Event
	if err := json.Unmarshal(data, &event); err != nil {
		return nil, fmt.Errorf("failed to parse the event file: %w", err)
	}
	return &event, nil
}
