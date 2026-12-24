package api

var SessionSuggestions = Method[SessionSuggestionsParams, []SessionSuggestion]{"session.suggestions"}

type SessionSuggestionsParams struct {
	ID      string `json:"id"`
	Trigger string `json:"trigger"`
	Query   string `json:"query"`
}

type SessionSuggestion struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}
