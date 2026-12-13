package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"syscall"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"sluicework/internal/awsspot"
	"sluicework/internal/githubapp"
	"sluicework/internal/githubqueue"
	"sluicework/internal/publication"
	"sluicework/internal/spot"
)

func privateQueueFile(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > limit {
		return nil, errors.New("reconciliation files must be private regular files (chmod 600) within the supported size")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(raw)) > limit {
		return nil, errors.New("reconciliation file exceeds the supported size")
	}
	return raw, err
}
func privateQueueJSON(path string, dest any) error {
	raw, err := privateQueueFile(path, 128<<10)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err = d.Decode(dest); err != nil {
		return errors.New("invalid private reconciliation JSON")
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return errors.New("trailing reconciliation JSON")
	}
	return nil
}
func reconcileGitHubQueueCommand(ctx context.Context, args []string, out io.Writer) error {
	var closers []io.Closer
	defer func() {
		for _, closer := range closers {
			_ = closer.Close()
		}
	}()
	flags := flag.NewFlagSet("github-queue-reconcile", flag.ContinueOnError)
	cfgFile := flags.String("config", os.Getenv("SLUICEWORK_CONFIG"), "private dispatcher configuration")
	build := flags.String("inspect-build", "", "inspect repositoryID:runID:attempt:kind with the configured GitHub App")
	rescan := flags.Bool("rescan", false, "schedule discovery of the inspected build under the normal lease")
	handoff := flags.Bool("reserve-handoff", false, "reserve an authenticated pending handoff on a paused restored target")
	key := flags.String("request-key", "", "exact publication storage key to inspect")
	resolution := flags.String("resolution", "", "private version-bound resolution JSON")
	apply := flags.Bool("apply", false, "apply the explicit resolution; otherwise inspect only")
	table := flags.String("table", "", "DynamoDB queue table for a serverless dispatcher")
	region := flags.String("region", "", "queue table/secret AWS region")
	secret := flags.String("app-key-secret-arn", "", "existing App-key secret ARN (required for DynamoDB apply)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if (*rescan && *build == "") || (*build != "" && (*apply || *key != "" || *resolution != "" || *handoff)) {
		return errors.New("use --inspect-build KEY with optional --rescan alone")
	}
	if (*handoff && (!*apply || *key != "")) || flags.NArg() != 0 || (*apply && *resolution == "") || (!*apply && (*resolution != "" || (*key == "" && *build == ""))) || (*table != "" && *region == "") || (*table == "" && (*region != "" || *secret != "")) {
		return errors.New("inspect with --request-key, or apply with --resolution FILE --apply; DynamoDB requires --table and --region")
	}
	var cfg githubqueue.Config
	if err := privateQueueJSON(*cfgFile, &cfg); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	local, err := user.Current()
	if err != nil {
		return errors.New("cannot identify the local reconciliation operator")
	}
	actor := "local:" + local.Uid + ":" + local.Username
	var store interface {
		githubqueue.Store
		githubqueue.RecordReader
	}
	scope := ""
	var keyMaterial []byte
	var cloudConfig func() error
	var makeFleet func(*githubqueue.Engine) error
	if *table == "" {
		if !filepath.IsAbs(cfg.StateFile) {
			return errors.New("local reconciliation requires the dispatcher's absolute stateFile")
		}
		// Do not create an empty queue merely to inspect a mistyped location.
		f, err := os.OpenFile(cfg.StateFile, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		f.Close()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return errors.New("queue state must be a private regular file")
		}
		db, err := sql.Open("sqlite", cfg.StateFile)
		if err != nil {
			return err
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		if *apply {
			s, err := githubqueue.NewSQLiteStore(db)
			if err != nil {
				return err
			}
			store = s
		} else {
			store = &githubqueue.SQLiteStore{DB: db}
		}
		scope = "sqlite:" + cfg.StateFile
		cloudConfig = func() error {
			var err error
			keyMaterial, err = privateQueueFile(cfg.PrivateKeyFile, 16384)
			return err
		}
		makeFleet = func(engine *githubqueue.Engine) error {
			if cfg.Spot == nil {
				return nil
			}
			cloud, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Spot.Region))
			if err != nil {
				return errors.New("cannot load fleet execution identity")
			}
			storage, err := spot.OpenSQLite(cfg.StateFile, cfg.BackendID)
			if err != nil {
				return err
			}
			fleet, err := awsspot.NewFleet(ctx, *cfg.Spot, cfg.BackendID, queueRepoNames(cfg), githubapp.Config{AccountType: cfg.AccountType, AppID: cfg.AppID, InstallationID: cfg.InstallationID}, keyMaterial, cloud, storage)
			if err != nil {
				storage.Close()
				return err
			}
			engine.Fleet = fleet
			// The dedicated connection is closed when this command's context ends.
			closers = append(closers, storage)
			return nil
		}
	} else {
		cloud, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(*region))
		if err != nil {
			return errors.New("cannot load queue execution identity")
		}
		identity, err := sts.NewFromConfig(cloud).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil || identity.Arn == nil || identity.Account == nil {
			return errors.New("cannot authenticate the AWS reconciliation operator")
		}
		actor += ";aws:" + *identity.Arn
		scope = "dynamodb:" + *identity.Account + ":" + *region + ":" + *table
		s := &githubqueue.DynamoStore{Client: dynamodb.NewFromConfig(cloud), Table: *table}
		store = s
		cloudConfig = func() error {
			if *secret == "" {
				return errors.New("DynamoDB apply requires --app-key-secret-arn")
			}
			value, err := secretsmanager.NewFromConfig(cloud).GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: secret})
			if err != nil {
				return errors.New("cannot read configured App secret")
			}
			keyMaterial = value.SecretBinary
			if value.SecretString != nil {
				keyMaterial = []byte(*value.SecretString)
			}
			return nil
		}
		makeFleet = func(engine *githubqueue.Engine) error {
			if cfg.Spot == nil {
				return nil
			}
			runner := cloud.Copy()
			runner.Region = cfg.Spot.Region
			fleet, err := awsspot.NewFleet(ctx, *cfg.Spot, cfg.BackendID, queueRepoNames(cfg), githubapp.Config{AccountType: cfg.AccountType, AppID: cfg.AppID, InstallationID: cfg.InstallationID}, keyMaterial, runner, &awsspot.DynamoStore{Client: s.Client, Table: s.Table, BackendID: cfg.BackendID})
			if err != nil {
				return err
			}
			engine.Fleet = fleet
			return nil
		}
	}
	engine := &githubqueue.Engine{Store: store, ID: cfg.BackendID}
	scope += fmt.Sprintf(":app:%d:installation:%d", cfg.AppID, cfg.InstallationID)
	if *build != "" {
		if err := cloudConfig(); err != nil {
			return err
		}
		// A diagnostic never initializes the publication schema or fleet.
		cfg.ConditionalPublication = false
		reader, err := githubqueue.NewEngine(cfg, keyMaterial, store)
		if err != nil {
			return err
		}
		report, err := reader.InspectBuild(ctx, *build, *rescan)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(report)
	}
	if !*apply {
		plan, err := engine.InspectPublication(ctx, scope, *key)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(plan)
	}
	var plan githubqueue.ResolutionPlan
	var reservation githubqueue.HandoffPlan
	if *handoff {
		if !cfg.ConditionalPublication {
			return errors.New("conditional publication support is not configured")
		}
		raw, err := privateQueueFile(*resolution, 128<<10)
		if err != nil {
			return err
		}
		if publication.Decode(raw, &reservation) != nil {
			return errors.New("invalid private handoff plan")
		}
	} else {
		if err := privateQueueJSON(*resolution, &plan); err != nil {
			return err
		}
		if *key != "" && plan.Binding.RequestKey != *key {
			return errors.New("resolution does not bind the requested key")
		}
	}
	if err := cloudConfig(); err != nil {
		return err
	}
	engine, err = githubqueue.NewEngine(cfg, keyMaterial, store)
	if err != nil {
		return err
	}
	if err := makeFleet(engine); err != nil {
		return err
	}
	if *handoff {
		audit, err := engine.ReserveHandoff(ctx, scope, actor, reservation)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"reserved": true, "auditDigest": audit, "requestId": reservation.RequestID})
	}
	if err := engine.ResolvePublication(ctx, scope, actor, plan); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{"resolved": true, "resolutionId": plan.ID, "requestId": plan.Binding.RequestID})
}

func queueRepoNames(cfg githubqueue.Config) []string {
	result := []string{}
	for _, repo := range cfg.Repositories {
		result = append(result, repo.Name)
	}
	return result
}
