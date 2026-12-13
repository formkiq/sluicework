package githubqueue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Discovery records are hints only. They contain neither request bodies nor
// authorization decisions. Only the ordinary queue CAS admits a worker.
type admissionTiming struct {
	Path          string     `json:"path,omitempty"`
	FirstObserved time.Time  `json:"firstObserved"`
	Validated     time.Time  `json:"validated"`
	Admitted      time.Time  `json:"admitted"`
	Receipt       *time.Time `json:"receipt,omitempty"`
	WorkerStart   *time.Time `json:"workerStart,omitempty"`
}
type candidateHint struct {
	Fresh                              bool `json:",omitempty"`
	Latest                             int  `json:",omitempty"`
	Run                                int64
	Attempt                            int
	Kind, Path, Stage, Outcome, Reason string
	First, Last, Next                  time.Time
	ArtifactCreated                    *time.Time `json:",omitempty"`
	Failures                           int
	Ticks                              int
	Delayed                            bool
}

func (h candidateHint) key(repo int64) string {
	return fmt.Sprintf("%d:%d:%d:%s", repo, h.Run, h.Attempt, h.Kind)
}
func (h candidateHint) log(repo int64, elapsed time.Duration) {
	slog.Info("dispatcher_discovery", "repository_id", repo, "kind", h.Kind, "run_id", h.Run, "attempt", h.Attempt, "path", h.Path, "stage", h.Stage, "outcome", h.Outcome, "reason", h.Reason, "elapsed_ms", elapsed.Milliseconds(), "retry_at", h.Next, "artifact_created", h.ArtifactCreated, "observed_at", h.First, "delayed", h.Delayed)
}

type sweep struct {
	Page               int
	LastComplete       time.Time
	LastProgress       time.Time
	OverlapFor         int  `json:",omitempty"`
	RetryCountMismatch bool `json:",omitempty"`
}
type discoveryState struct {
	Version           int64
	Started, LastTick time.Time
	Rotation          int
	Cursors           map[string]sweep
	Pending           map[string]*candidateHint
	RecentAdmissions  map[string]int64 `json:",omitempty"`
	Counts            map[string]int64
}

func discoveryKey(cfg Config, repo Repository) string {
	return fmt.Sprintf("discovery:%s:%d:%d:%d", cfg.BackendID, cfg.AppID, cfg.InstallationID, repo.ID)
}

type discoveryStore interface {
	loadDiscovery(context.Context, string) (discoveryState, error)
	saveDiscovery(context.Context, string, discoveryState) error
}

func decodeDiscovery(body []byte) (discoveryState, error) {
	s := discoveryState{Cursors: map[string]sweep{}, Pending: map[string]*candidateHint{}, Counts: map[string]int64{}}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &s); err != nil || s.Version <= 0 || s.Pending == nil || s.Cursors == nil || s.Counts == nil {
			return s, errors.New("invalid discovery checkpoint")
		}
	}
	return s, nil
}
func (s *SQLiteStore) loadDiscovery(ctx context.Context, key string) (discoveryState, error) {
	var body []byte
	err := s.DB.QueryRowContext(ctx, "SELECT body FROM github_discovery WHERE id=?", key).Scan(&body)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return discoveryState{}, err
	}
	return decodeDiscovery(body)
}
func encodeDiscovery(state discoveryState) ([]byte, error) {
	state.Version++
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > 350000 {
		return nil, errors.New("discovery checkpoint exceeds bound")
	}
	return raw, nil
}
func (s *SQLiteStore) saveDiscovery(ctx context.Context, key string, state discoveryState) error {
	body, err := encodeDiscovery(state)
	if err != nil {
		return err
	}
	res, err := s.DB.ExecContext(ctx, "INSERT INTO github_discovery(id,version,body) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET version=excluded.version, body=excluded.body WHERE github_discovery.version=?", key, state.Version+1, body, state.Version)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}
func (s *DynamoStore) loadDiscovery(ctx context.Context, key string) (discoveryState, error) {
	yes := true
	o, err := s.Client.GetItem(ctx, &dynamodb.GetItemInput{TableName: &s.Table, ConsistentRead: &yes, Key: map[string]types.AttributeValue{"id": textAttribute(key)}})
	if err != nil {
		return discoveryState{}, err
	}
	if len(o.Item) == 0 {
		return decodeDiscovery(nil)
	}
	body, ok := o.Item["body"].(*types.AttributeValueMemberS)
	if !ok {
		return discoveryState{}, ErrConflict
	}
	return decodeDiscovery([]byte(body.Value))
}
func (s *DynamoStore) saveDiscovery(ctx context.Context, key string, state discoveryState) error {
	body, err := encodeDiscovery(state)
	if err != nil {
		return err
	}
	in := &dynamodb.PutItemInput{TableName: &s.Table, Item: map[string]types.AttributeValue{"id": textAttribute(key), "version": numberAttribute(state.Version + 1), "body": textAttribute(string(body))}, ConditionExpression: pointer("attribute_not_exists(id)")}
	if state.Version > 0 {
		in.ConditionExpression = pointer("#version = :version")
		in.ExpressionAttributeNames = map[string]string{"#version": "version"}
		in.ExpressionAttributeValues = map[string]types.AttributeValue{":version": numberAttribute(state.Version)}
	}
	_, err = s.Client.PutItem(ctx, in)
	if conditional(err) {
		return ErrConflict
	}
	return err
}
