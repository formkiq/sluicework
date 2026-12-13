package githubqueue

import (
	"context"
	"errors"
	"time"

	"sluicework/internal/githubapp"
	"sluicework/internal/publication"
)

func NewEngine(cfg Config, key []byte, store interface {
	Store
	RecordReader
}) (*Engine, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	peer := &Peer{Config: cfg, Clients: map[string]RepositoryAPI{}, Store: store}
	for _, repo := range cfg.Repositories {
		client, err := githubapp.NewWithPEM(queueAppConfig(cfg, repo.Name), key)
		if err != nil {
			return nil, err
		}
		peer.Clients[repo.Name] = client
	}
	return configurePublication(&Engine{Store: store, GitHub: peer, ID: cfg.BackendID, PrivateRunnerLossLog: privateRunnerLossLog}, peer)
}

// NewLocalEngine preserves the private-file checks used by server installations.
func NewLocalEngine(cfg Config, store interface {
	Store
	RecordReader
}) (*Engine, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	peer := &Peer{Config: cfg, Clients: map[string]RepositoryAPI{}, Store: store}
	for _, repo := range cfg.Repositories {
		client, err := githubapp.New(queueAppConfig(cfg, repo.Name))
		if err != nil {
			return nil, err
		}
		peer.Clients[repo.Name] = client
	}
	return configurePublication(&Engine{Store: store, GitHub: peer, ID: cfg.BackendID, PrivateRunnerLossLog: privateRunnerLossLog}, peer)
}

func configurePublication(engine *Engine, peer *Peer) (*Engine, error) {
	if !peer.Config.ConditionalPublication {
		return engine, nil
	}
	var store publication.Store
	switch state := engine.Store.(type) {
	case *SQLiteStore:
		var err error
		store, err = publication.NewSQLite(state.DB)
		if err != nil {
			return nil, err
		}
	case *DynamoStore:
		store = &publication.DynamoStore{Client: state.Client, Table: state.Table}
	default:
		return nil, errors.New("conditional publication requires a qualified durable store")
	}
	provider := &PublicationProvider{Peer: peer, Store: store}
	peer.Conditional = provider
	engine.Publications = &publication.Service{Store: store, Provider: provider, Owner: peer.Config.BackendID, Now: peer.Now}
	return engine, nil
}

func queueAppConfig(cfg Config, repository string) githubapp.Config {
	kind := cfg.AccountType
	if kind == "" {
		kind = "auto"
	}
	return githubapp.Config{AccountType: kind, AppID: cfg.AppID, InstallationID: cfg.InstallationID, Repository: repository, OrganizationRunners: kind != "personal", PrivateKeyFile: cfg.PrivateKeyFile}
}

// Run hosts the identical dispatcher in an always-on Sluicework process.
func (e *Engine) Run(ctx context.Context, interval time.Duration, report func(error)) error {
	if interval < 15*time.Second || interval > time.Minute {
		return errors.New("dispatcher poll interval must be 15–60 seconds")
	}
	// Always-on servers use a separate worker with the process context, never
	// the queue tick/termination deadline. Join it before closing fleet storage.
	if collector, ok := e.Fleet.(interface{ CaptureDiagnostics(context.Context) }); ok {
		diagnosticCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			timer := time.NewTicker(2 * time.Second)
			defer timer.Stop()
			for {
				collector.CaptureDiagnostics(diagnosticCtx)
				select {
				case <-diagnosticCtx.Done():
					return
				case <-timer.C:
				}
			}
		}()
		defer func() { stop(); <-done }()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := e.Tick(ctx); err != nil && ctx.Err() == nil && report != nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
