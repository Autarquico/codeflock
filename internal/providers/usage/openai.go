package usage

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The completions usage groups by model; the costs cannot, so OpenAI's cost is
// only a total and is not split among the models.
type openAIPage struct {
	Data []struct {
		Results []struct {
			Model            *string `json:"model"`
			InputTokens      int64   `json:"input_tokens"` // includes the cached ones
			OutputTokens     int64   `json:"output_tokens"`
			InputCached      int64   `json:"input_cached_tokens"`
			InputCacheWrites int64   `json:"input_cache_write_tokens"`
			Amount           struct {
				Value    json.Number `json:"value"`
				Currency string      `json:"currency"`
			} `json:"amount"`
		} `json:"results"`
	} `json:"data"`
	HasMore  bool   `json:"has_more"`
	NextPage string `json:"next_page"`
}

func (p openAIPage) next() (string, string) {
	if !p.HasMore {
		return "", ""
	}
	if p.NextPage == "" {
		return "", unexpectedAnswer
	}
	return p.NextPage, ""
}

func (c *Client) openai(ctx context.Context, from, to time.Time) Provider {
	const name = "openai"
	if c.keys.openai == "" {
		return unsupported(name)
	}
	request := func(path string, extra url.Values) func(string) (*http.Request, error) {
		return func(cursor string) (*http.Request, error) {
			q := url.Values{
				"start_time":   {strconv.FormatInt(from.Unix(), 10)},
				"end_time":     {strconv.FormatInt(to.Unix(), 10)},
				"bucket_width": {"1d"},
			}
			for k, v := range extra {
				q[k] = v
			}
			if cursor != "" {
				q.Set("page", cursor)
			}
			req, err := get(ctx, c.Origins.OpenAI, path, q)
			if err == nil {
				req.Header.Set("Authorization", "Bearer "+c.keys.openai)
			}
			return req, err
		}
	}
	l, total := newLedger(), new(big.Rat)
	reason := both(
		func() string {
			build := request("/v1/organization/usage/completions", url.Values{"group_by": {"model"}, "limit": {"31"}})
			return c.walk(ctx, build, func(body []byte) (string, string) {
				var p openAIPage
				if json.Unmarshal(body, &p) != nil {
					return "", unexpectedAnswer
				}
				for _, bucket := range p.Data {
					for _, r := range bucket.Results {
						model := ""
						if r.Model != nil {
							model = *r.Model
						}
						t := Tokens{Input: max(r.InputTokens-r.InputCached, 0), Output: r.OutputTokens, CacheRead: r.InputCached, CacheWrite: r.InputCacheWrites}
						if !l.addTokens(model, t) {
							return "", unexpectedAnswer
						}
					}
				}
				return p.next()
			})
		},
		func() string {
			build := request("/v1/organization/costs", url.Values{"limit": {"40"}})
			return c.walk(ctx, build, func(body []byte) (string, string) {
				var p openAIPage
				if json.Unmarshal(body, &p) != nil {
					return "", unexpectedAnswer
				}
				for _, bucket := range p.Data {
					for _, r := range bucket.Results {
						value, ok := new(big.Rat).SetString(r.Amount.Value.String())
						if !ok || !strings.EqualFold(r.Amount.Currency, "usd") {
							return "", unexpectedAnswer
						}
						total.Add(total, value)
					}
				}
				return p.next()
			})
		},
	)
	if reason != "" {
		return unknown(name, reason)
	}
	return Provider{Name: name, State: OK, Models: l.list(), TotalCostUSD: usd(total)}
}
