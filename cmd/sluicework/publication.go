package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"sluicework/internal/githubqueue"
	"sluicework/internal/publication"
)

func publicationExport(ctx context.Context, service *publication.Service) ([]byte, error) {
	if service == nil {
		return nil, errors.New("publication owner is not configured")
	}
	snapshot, e := publication.Export(ctx, service.Store, service.Owner, time.Now().UTC())
	if e != nil {
		return nil, e
	}
	raw, e := json.Marshal(snapshot)
	if e != nil {
		return nil, e
	}
	if len(raw) > 64<<20 {
		return nil, errors.New("publication backup exceeds supported size")
	}
	return raw, nil
}

func publicationCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("publication {backup|restore} --config SERVER_CONFIG --file PRIVATE_BACKUP")
	}
	mode := args[0]
	flags := flag.NewFlagSet("publication", flag.ContinueOnError)
	configPath := flags.String("config", "", "server configuration")
	file := flags.String("file", "", "private backup file")
	if e := flags.Parse(args[1:]); e != nil {
		return e
	}
	if flags.NArg() != 0 || *file == "" || (mode != "backup" && mode != "restore") {
		return errors.New("select publication backup or restore and a private --file")
	}
	var cfg serverConfig
	if e := readConfig(*configPath, &cfg); e != nil {
		return e
	}
	service, close, e := openPublicationAdmin(ctx, cfg.Publication)
	if e != nil {
		return e
	}
	defer close()
	if service == nil {
		return errors.New("configure the publication schedule owner first")
	}
	if mode == "backup" {
		snapshot, e := publication.Export(ctx, service.Store, service.Owner, time.Now().UTC())
		if e != nil {
			return e
		}
		raw, e := json.Marshal(snapshot)
		if e != nil {
			return e
		}
		if len(raw) > 64<<20 {
			return errors.New("publication backup exceeds supported size; archive retired history first")
		}
		f, e := os.OpenFile(*file, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
		if e != nil {
			return e
		}
		_, e = f.Write(raw)
		closeErr := f.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		fmt.Fprintln(out, "Private publication state backup written")
		return nil
	}
	f, e := os.OpenFile(*file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 64<<20 {
		return errors.New("publication backup must be a private regular file below 64 MiB")
	}
	var snapshot publication.Backup
	decoder := json.NewDecoder(io.LimitReader(f, 64<<20+1))
	decoder.DisallowUnknownFields()
	if e = decoder.Decode(&snapshot); e != nil {
		return errors.New("invalid publication backup")
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return errors.New("invalid trailing publication backup data")
	}
	if e = publication.Restore(ctx, service.Store, snapshot, service.Owner); e != nil {
		return e
	}
	fmt.Fprintln(out, "Publication targets restored paused; reconcile current source, live inventory and outstanding publishers before enabling")
	return nil
}

// This connection controls the same durable store as the configured schedule
// owner. The admin process does not start a second publication evaluator.
type publicationConnection struct {
	QueueConfigFile string `json:"queueConfigFile"`
	Mode            string `json:"mode"`
	Table           string `json:"table,omitempty"`
	Region          string `json:"region,omitempty"`
}

func openPublicationAdmin(ctx context.Context, c *publicationConnection) (*publication.Service, func(), error) {
	close := func() {}
	if c == nil {
		return nil, close, nil
	}
	if !filepath.IsAbs(c.QueueConfigFile) {
		return nil, close, errors.New("publication queueConfigFile must be an absolute private path")
	}
	var cfg githubqueue.Config
	if e := readConfig(c.QueueConfigFile, &cfg); e != nil {
		return nil, close, e
	}
	if !cfg.ConditionalPublication {
		return nil, close, errors.New("enable the conditional publication contract on the selected dispatcher")
	}
	var engine *githubqueue.Engine
	var e error
	switch c.Mode {
	case "sqlite":
		if !filepath.IsAbs(cfg.StateFile) {
			return nil, close, errors.New("publication SQLite state must be an absolute private path")
		}
		f, e := os.OpenFile(cfg.StateFile, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
		if e != nil {
			return nil, close, e
		}
		st, e := f.Stat()
		f.Close()
		if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
			return nil, close, errors.New("publication state must be a private regular file")
		}
		db, e := sql.Open("sqlite", cfg.StateFile)
		if e != nil {
			return nil, close, e
		}
		db.SetMaxOpenConns(1)
		close = func() { db.Close() }
		store, e := githubqueue.NewSQLiteStore(db)
		if e != nil {
			close()
			return nil, func() {}, e
		}
		engine, e = githubqueue.NewLocalEngine(cfg, store)
	case "dynamodb":
		if c.Table == "" || c.Region == "" {
			return nil, close, errors.New("configure the publication table and region explicitly")
		}
		cloud, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.Region))
		if err != nil {
			return nil, close, errors.New("publication AWS execution identity is unavailable")
		}
		engine, e = githubqueue.NewLocalEngine(cfg, &githubqueue.DynamoStore{Client: dynamodb.NewFromConfig(cloud), Table: c.Table})
	default:
		return nil, close, errors.New("publication mode must be sqlite or dynamodb")
	}
	if e != nil {
		close()
		return nil, func() {}, e
	}
	return engine.Publications, close, nil
}
