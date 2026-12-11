package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"sluicework/internal/githubapp"
	"sluicework/internal/githubqueue"
	"sluicework/internal/repostatus"
	"sluicework/internal/statusconsole"
	"sluicework/web"
)

func initializeStatus(ctx context.Context) (*statusconsole.HTTP, error) {
	var cfg githubqueue.Config
	raw, err := readQueueConfig(os.Getenv("QUEUE_CONFIG"))
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		return nil, errors.New("invalid status configuration")
	}
	if err = cfg.Validate(); err != nil {
		return nil, errors.New("invalid status repository configuration")
	}
	cloud, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, errors.New("status execution identity is unavailable")
	}
	secrets := secretsmanager.NewFromConfig(cloud)
	readSecret := func(arn string) ([]byte, error) {
		if arn == "" {
			return nil, errors.New("missing status secret")
		}
		value, e := secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &arn})
		if e != nil {
			return nil, errors.New("status secret is unavailable")
		}
		if value.SecretString != nil {
			return []byte(*value.SecretString), nil
		}
		return value.SecretBinary, nil
	}
	key, err := readSecret(os.Getenv("GITHUB_KEY_SECRET_ARN"))
	if err != nil {
		return nil, err
	}
	oauth, err := readSecret(os.Getenv("STATUS_OAUTH_SECRET_ARN"))
	if err != nil {
		return nil, err
	}
	sources := map[string]repostatus.Source{}
	priorities := map[string]string{}
	for _, repo := range cfg.Repositories {
		client, e := githubapp.NewWithPEM(githubapp.Config{AppID: cfg.AppID, InstallationID: cfg.InstallationID, AccountType: cfg.AccountType, Repository: repo.Name}, key)
		if e != nil {
			return nil, errors.New("invalid status App identity")
		}
		sources[repo.Name] = githubapp.RepositoryStatusSource{Client: client, BackendID: cfg.BackendID, ExpectedID: repo.ID}
		priorities[repo.Name] = string(repo.Priority)
	}
	ids := []int64{}
	for _, raw := range strings.Split(os.Getenv("STATUS_GITHUB_USER_IDS"), ",") {
		id, e := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if e != nil {
			return nil, errors.New("invalid status account allowlist")
		}
		ids = append(ids, id)
	}
	table := os.Getenv("QUEUE_TABLE")
	if table == "" {
		return nil, errors.New("missing status queue table")
	}
	reports := &statusconsole.Reports{Repositories: &repostatus.Service{Sources: sources, Priorities: priorities}, Queue: githubqueue.StatusDynamoReader{Client: dynamodb.NewFromConfig(cloud), Table: table}, Config: cfg}
	return statusconsole.NewHTTP(os.Getenv("STATUS_ORIGIN"), os.Getenv("STATUS_OAUTH_CLIENT_ID"), string(oauth), ids, reports, web.Handler())
}

func serveStatus() {
	var handler *statusconsole.HTTP
	var retry, refreshed time.Time
	// Only selected by protected function configuration. No HTTP input can enter
	// the scheduler, collector, runner broker or any write-capable engine.
	lambda.Start(func(ctx context.Context, event events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		bounded, finish := context.WithTimeout(ctx, 25*time.Second)
		defer finish()
		if (handler == nil || time.Since(refreshed) > 15*time.Minute) && !time.Now().Before(retry) {
			init, cancel := context.WithTimeout(bounded, 8*time.Second)
			var err error
			handler, err = initializeStatus(init)
			if err != nil {
				log.Print("status initialization failed: ", err)
			}
			refreshed = time.Now()
			cancel()
			retry = time.Now().Add(time.Minute)
		}
		if handler == nil {
			return events.APIGatewayV2HTTPResponse{StatusCode: 503, Headers: map[string]string{"Cache-Control": "no-store"}, Body: "Status console is unavailable. Check protected function configuration."}, nil
		}
		return handler.Gateway(bounded, event)
	})
}
