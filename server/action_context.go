package main

// ActionContext passed from action buttons. Mattermost keeps the context
// server side, but a user can also call the endpoint directly, so every field
// here must be treated as user input.
type ActionContext struct {
	SilenceID string `json:"silence_id"`
	ConfigID  string `json:"config_id"`
	Action    string `json:"action"`
}

// Action type for decoding action buttons
type Action struct {
	Context *ActionContext `json:"context"`
	PostID  string         `json:"post_id"`
}
