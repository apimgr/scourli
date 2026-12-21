package graphql

import (
	"context"
	"errors"
	"time"

	"github.com/apimgr/scourli/src/common/output"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/direct"
	"github.com/apimgr/scourli/src/model"
	"github.com/graphql-go/graphql"
)

var processStartedAt = time.Now()

func dependenciesFromContext(ctx context.Context) Dependencies {
	if ctx == nil {
		return Dependencies{}
	}
	dependencies, _ := ctx.Value(dependenciesContextKey{}).(Dependencies)
	return dependencies
}

// resolveSearch executes a search through the same aggregator used by REST.
func resolveSearch(p graphql.ResolveParams) (interface{}, error) {
	dependencies := dependenciesFromContext(p.Context)
	if dependencies.Aggregator == nil {
		return nil, errors.New("search service is unavailable")
	}
	queryText, _ := p.Args["q"].(string)
	query := model.NewQuery(queryText)
	query.PerPage = 250
	if category, ok := p.Args["category"].(string); ok && category != "" {
		query.Category = model.ParseCategory(category)
	}
	if page, ok := p.Args["page"].(int); ok {
		if page < 1 || page > 1000 {
			return nil, errors.New("page must be between 1 and 1000")
		}
		query.Page = page
	}
	if language, ok := p.Args["lang"].(string); ok && language != "" {
		query.Language = language
	}
	if limit, ok := p.Args["limit"].(int); ok {
		if limit < 1 || limit > 250 {
			return nil, errors.New("limit must be between 1 and 250")
		}
		query.PerPage = limit
	}
	if safeSearch, ok := p.Args["safeSearch"].(int); ok {
		if safeSearch < 0 || safeSearch > 2 {
			return nil, errors.New("safeSearch must be 0, 1, or 2")
		}
		query.SafeSearch = safeSearch
	}
	if timeRange, ok := p.Args["timeRange"].(string); ok {
		query.TimeRange = timeRange
	}
	if timeFrom, ok := p.Args["timeFrom"].(string); ok {
		if _, err := time.Parse("2006-01-02", timeFrom); err != nil {
			return nil, errors.New("timeFrom must use YYYY-MM-DD format")
		}
		query.DateAfter = timeFrom
	}
	if timeTo, ok := p.Args["timeTo"].(string); ok {
		if _, err := time.Parse("2006-01-02", timeTo); err != nil {
			return nil, errors.New("timeTo must use YYYY-MM-DD format")
		}
		query.DateBefore = timeTo
	}
	if query.TimeRange == "custom" && (query.DateAfter == "" || query.DateBefore == "") {
		return nil, errors.New("custom timeRange requires timeFrom and timeTo")
	}
	if query.DateAfter != "" && query.DateBefore != "" {
		from, _ := time.Parse("2006-01-02", query.DateAfter)
		to, _ := time.Parse("2006-01-02", query.DateBefore)
		if from.After(to) {
			return nil, errors.New("timeFrom must not be after timeTo")
		}
	}
	if region, ok := p.Args["region"].(string); ok {
		query.Region = region
	}
	switch engines := p.Args["engines"].(type) {
	case []interface{}:
		for _, engineName := range engines {
			if name, valid := engineName.(string); valid {
				query.Engines = append(query.Engines, name)
			}
		}
	case []string:
		query.Engines = append(query.Engines, engines...)
	}
	results, err := dependencies.Aggregator.Search(p.Context, query)
	if err != nil {
		return nil, err
	}
	pageResults := results.GetPage(query.Page)
	items := make([]map[string]interface{}, 0, len(pageResults))
	for _, result := range pageResults {
		thumbnail := result.Thumbnail
		if dependencies.ThumbnailRewriter != nil {
			thumbnail = dependencies.ThumbnailRewriter(thumbnail)
		}
		imageURL := result.ImageURL
		if imageURL == "" && result.Category == model.CategoryImages && result.Metadata != nil {
			imageURL, _ = result.Metadata["full_image"].(string)
		}
		if dependencies.ThumbnailRewriter != nil {
			imageURL = dependencies.ThumbnailRewriter(imageURL)
		}
		published := ""
		if !result.PublishedAt.IsZero() {
			published = result.PublishedAt.UTC().Format(time.RFC3339)
		}
		items = append(items, map[string]interface{}{
			"title": result.Title, "url": result.URL, "content": result.Content,
			"engine": result.Engine, "score": result.Score,
			"imageUrl": imageURL, "thumbnail": thumbnail,
			"imageWidth": result.ImageWidth, "imageHeight": result.ImageHeight,
			"imageFormat": result.ImageFormat, "fileSize": result.FileSize,
			"duration": result.Duration, "viewCount": float64(result.ViewCount), "embedUrl": result.EmbedURL,
			"published": published, "author": result.Author, "domain": result.Domain,
			"category": result.Category.String(),
		})
	}
	return map[string]interface{}{
		"query": results.Query, "category": results.Category.String(), "results": items,
		"totalResults": results.TotalResults, "page": results.Page, "perPage": results.PerPage,
		"totalPages": results.TotalPages, "searchTime": results.SearchTime,
		"engines": results.Engines, "suggestions": results.Suggestions,
	}, nil
}

func resolveAutocomplete(p graphql.ResolveParams) (interface{}, error) {
	dependencies := dependenciesFromContext(p.Context)
	if dependencies.Autocomplete == nil {
		return []string{}, nil
	}
	query, _ := p.Args["q"].(string)
	return dependencies.Autocomplete(p.Context, query), nil
}

func resolveHealth(p graphql.ResolveParams) (interface{}, error) {
	dependencies := dependenciesFromContext(p.Context)
	if dependencies.API != nil {
		health := dependencies.API.HealthForGraphQL()
		return map[string]interface{}{
			"project": map[string]interface{}{"name": health.Project.Name, "tagline": health.Project.Tagline, "description": health.Project.Description},
			"status":  health.Status, "pendingRestart": health.PendingRestart, "restartReason": health.RestartReason,
			"version": health.Version, "goVersion": health.GoVersion,
			"build":  map[string]interface{}{"commit": health.Build.Commit, "date": health.Build.Date},
			"uptime": health.Uptime, "mode": health.Mode, "dbType": health.DBType,
			"dbLocality": health.DBLocality, "timestamp": health.Timestamp,
			"features": map[string]interface{}{
				"tor":   map[string]interface{}{"enabled": health.Features.Tor.Enabled, "running": health.Features.Tor.Running, "state": health.Features.Tor.State, "status": health.Features.Tor.Status, "hostname": health.Features.Tor.Hostname},
				"i2p":   map[string]interface{}{"enabled": health.Features.I2P.Enabled, "running": health.Features.I2P.Running, "state": health.Features.I2P.State, "status": health.Features.I2P.Status, "hostname": health.Features.I2P.Hostname, "provider": health.Features.I2P.Provider},
				"geoip": health.Features.GeoIP,
				"cache": map[string]interface{}{"fallback": health.Features.Cache.Fallback},
			},
			"checks": map[string]interface{}{
				"database": health.Checks.Database, "cache": health.Checks.Cache, "disk": health.Checks.Disk,
				"scheduler": health.Checks.Scheduler, "tor": health.Checks.Tor, "i2p": health.Checks.I2P,
			},
			"stats": map[string]interface{}{"requestsTotal": health.Stats.RequestsTotal, "requests24h": health.Stats.Requests24h, "activeConns": health.Stats.ActiveConns},
		}, nil
	}
	startedAt := dependencies.StartedAt
	if startedAt.IsZero() {
		startedAt = processStartedAt
	}
	status := "healthy"
	if dependencies.Aggregator == nil || len(dependencies.Aggregator.EngineNames()) == 0 {
		status = "degraded"
	}
	return map[string]interface{}{
		"status": status, "version": config.Version,
		"uptime": time.Since(startedAt).Round(time.Second).String(), "mode": "production",
	}, nil
}

func resolveDirectAnswer(p graphql.ResolveParams) (interface{}, error) {
	dependencies := dependenciesFromContext(p.Context)
	if dependencies.Direct == nil {
		return nil, errors.New("direct answer service is unavailable")
	}
	answerType, _ := p.Args["type"].(string)
	term, _ := p.Args["term"].(string)
	answer, err := dependencies.Direct.ProcessType(p.Context, direct.AnswerType(answerType), term)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"ok": answer.Error == "",
		"data": map[string]interface{}{
			"type": string(answer.Type), "term": answer.Term, "title": answer.Title,
			"description": answer.Description, "content": answer.Content,
			"source": answer.Source, "sourceUrl": answer.SourceURL,
			"cacheTtlSeconds": int(answer.CacheTTL.Seconds()), "found": answer.Error == "",
			"details": output.AllowAnswerFields("direct", string(answer.Type), answer.Data),
		},
	}, nil
}

func resolveInstant(p graphql.ResolveParams) (interface{}, error) {
	dependencies := dependenciesFromContext(p.Context)
	if dependencies.Instant == nil {
		return nil, errors.New("instant answer service is unavailable")
	}
	query, _ := p.Args["q"].(string)
	answer, err := dependencies.Instant.GenerateInstantAnswer(p.Context, query)
	if err != nil {
		return nil, err
	}
	if answer == nil {
		return map[string]interface{}{"ok": true, "data": map[string]interface{}{
			"query": query, "type": "", "title": "", "content": "", "source": "", "found": false,
		}}, nil
	}
	return map[string]interface{}{"ok": true, "data": map[string]interface{}{
		"query": answer.Query, "type": string(answer.Type), "title": answer.Title,
		"content": answer.Content, "source": answer.Source, "found": true,
		"details": output.AllowAnswerFields("instant", string(answer.Type), answer.Data),
	}}, nil
}
