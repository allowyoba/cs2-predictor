// Package liquipedia reads tournament metadata from LPDB v3
// (https://liquipedia.net/api).
//
// Access requires an API key requested from Liquipedia. Region and Stage fields haven't
// been verified against the live API, so leave them unset. Map only FullName and Series
// rather than guess at the payload.
package liquipedia

// Config points at the Liquipedia LPDB v3 API and carries the wiki to
// query and the API key.
type Config struct {
	BaseURL string
	Wiki    string
	APIKey  string
}

// DefaultConfig returns the real LPDB v3 endpoint scoped to the
// counterstrike wiki, with the given API key.
func DefaultConfig(apiKey string) Config {
	return Config{
		BaseURL: "https://api.liquipedia.net/api/v3/",
		Wiki:    "counterstrike",
		APIKey:  apiKey,
	}
}
