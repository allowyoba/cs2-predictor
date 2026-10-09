// Package grid reads team form and head-to-head data from GRID's Central Data and
// Series State GraphQL APIs (https://grid.gg/open-access/).
//
// A GRID API key is required. The exact allSeries/seriesState schema and team-filter
// arguments haven't been checked against a live authenticated API. The current queries
// use client-side name matching; once a key is available, verify the schema and use
// server-side filtering where supported.
package grid

// Config points at GRID's Open Access endpoints and carries the API key.
type Config struct {
	CentralDataURL string
	SeriesStateURL string
	APIKey         string
}

// DefaultConfig returns the real GRID Open Access endpoints with the given
// API key.
func DefaultConfig(apiKey string) Config {
	return Config{
		CentralDataURL: "https://api-op.grid.gg/central-data/graphql",
		SeriesStateURL: "https://api-op.grid.gg/live-data-feed/series-state/graphql",
		APIKey:         apiKey,
	}
}
