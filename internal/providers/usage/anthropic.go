package usage

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"time"
)

const (
	anthropicVersion = "2026-10-21"
	anthropicBeta    = "analytics-usage-cost-2026-08-24"
)

type anthropicPage struct {
	Data []struct {
		Group struct {
			Model string `json:"model"`
		} `json:"group"`
		Usage struct {
			Uncached      int64 `json:"uncached_input_tokens"`
			CacheCreation struct {
				OneHour int64 `json:"ephemeral_1h_input_tokens"`
				FiveMin int64 `json:"ephemeral_5m_input_tokens"`
			} `json:"cache_creation"`
			CacheRead int64 `json:"cache_read_input_tokens"`
			Output    int64 `json:"output_tokens"`
		} `json:"usage"`
		Cost struct {
			Amount   string `json:"amount"` // cents, six decimals
			Currency string `json:"currency"`
		} `json:"cost"`
	} `json:"data"`
	HasMore         bool   `json:"has_more"`
	NextPage        string `json:"next_page"`
	DataRefreshedAt string `json:"data_refreshed_at"`
}

func (p anthropicPage) next() (string, string) {
	if !p.HasMore {
		return "", ""
	}
	if p.NextPage == "" {
		return "", unexpectedAnswer
	}
	return p.NextPage, ""
}

func (c *Client) anthropic(ctx context.Context, from, to time.Time) Provider {
	const name = "anthropic"
	if c.keys.anthropic == "" {
		return unsupported(name)
	}
	l, refreshed := newLedger(), ""
	request := func(path string) func(string) (*http.Request, error) {
		return func(cursor string) (*http.Request, error) {
			q := url.Values{
				"starting_at": {from.Format(time.RFC3339)},
				"ending_at":   {to.Format(time.RFC3339)},
				"group_by[]":  {"model"},
				"limit":       {"1000"},
			}
			if cursor != "" {
				q.Set("page", cursor)
			}
			req, err := get(ctx, c.Origins.Anthropic, path, q)
			if err == nil {
				req.Header.Set("x-api-key", c.keys.anthropic)
				req.Header.Set("anthropic-version", anthropicVersion)
				req.Header.Set("anthropic-beta", anthropicBeta)
			}
			return req, err
		}
	}
	total := new(big.Rat)
	reason := both(
		func() string {
			return c.walk(ctx, request("/v1/organizations/analytics/usage"), func(body []byte) (string, string) {
				var p anthropicPage
				if json.Unmarshal(body, &p) != nil {
					return "", unexpectedAnswer
				}
				for _, row := range p.Data {
					u := row.Usage
					t := Tokens{Input: u.Uncached, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheCreation.OneHour + u.CacheCreation.FiveMin}
					if !l.addTokens(row.Group.Model, t) {
						return "", unexpectedAnswer
					}
				}
				refreshed = p.DataRefreshedAt
				return p.next()
			})
		},
		func() string {
			return c.walk(ctx, request("/v1/organizations/analytics/cost"), func(body []byte) (string, string) {
				var p anthropicPage
				if json.Unmarshal(body, &p) != nil {
					return "", unexpectedAnswer
				}
				for _, row := range p.Data {
					cents, ok := new(big.Rat).SetString(row.Cost.Amount)
					if !ok || row.Cost.Currency != "USD" {
						return "", unexpectedAnswer
					}
					l.addCost(row.Group.Model, cents)
					total.Add(total, cents)
				}
				return p.next()
			})
		},
	)
	if reason != "" {
		return unknown(name, reason)
	}
	return Provider{
		Name: name, State: OK, Models: l.list(),
		TotalCostUSD: usd(total.Quo(total, big.NewRat(100, 1))),
		RefreshedAt:  clean(refreshed),
	}
}
