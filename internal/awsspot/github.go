package awsspot

import (
	"context"
	"errors"
	"fmt"
	"sluicework/internal/githubapp"
	"sluicework/internal/spot"
	"sync"
	"time"
)

type GitHubRunners struct {
	Client  *githubapp.Client
	Clients map[string]*githubapp.Client
	mu      sync.Mutex
	pkg     spot.Package
	expires time.Time
}

func (g *GitHubRunners) runnerPackage(ctx context.Context, client *githubapp.Client) (spot.Package, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Now().Before(g.expires) {
		return g.pkg, nil
	}
	p, e := client.ChecksummedARMRunner(ctx)
	if e != nil {
		return spot.Package{}, errors.New("cannot verify the official ARM64 runner package")
	}
	g.pkg = spot.Package{URL: p.DownloadURL, SHA256: p.SHA256}
	g.expires = time.Now().Add(15 * time.Minute)
	return g.pkg, nil
}
func (g *GitHubRunners) Create(ctx context.Context, repository, name, label string) (spot.Registration, error) {
	client, e := g.client(repository)
	if e != nil {
		return spot.Registration{}, e
	}
	pkg, e := g.runnerPackage(ctx, client)
	if e != nil {
		return spot.Registration{}, fmt.Errorf("%w: package verification failed", spot.ErrRegistrationRejected)
	}
	grant, e := client.Create(ctx, name, []string{"Linux", "ARM64", label})
	if e != nil {
		return spot.Registration{}, e
	}
	return spot.Registration{ID: grant.Runner.ID, JIT: grant.JIT, Package: pkg}, nil
}
func runner(r githubapp.Runner) spot.Runner {
	labels := []string{}
	for _, l := range r.Labels {
		labels = append(labels, l.Name)
	}
	return spot.Runner{ID: r.ID, Online: r.Status == "online", Busy: r.Busy, Labels: labels}
}
func (g *GitHubRunners) Find(ctx context.Context, repository, name string) (spot.Runner, bool, error) {
	client, e := g.client(repository)
	if e != nil {
		return spot.Runner{}, false, e
	}
	var all []githubapp.Runner
	if len(g.Clients) > 0 {
		all, e = client.ListRunners(ctx)
	} else {
		all, e = client.SharedGroupRunners(ctx)
	}
	if e != nil {
		return spot.Runner{}, false, e
	}
	var found spot.Runner
	count := 0
	for _, r := range all {
		if r.Name == name {
			found = runner(r)
			count++
		}
	}
	if count > 1 {
		return found, false, errors.New("Spot registration name is ambiguous")
	}
	return found, count == 1, nil
}
func (g *GitHubRunners) Get(ctx context.Context, repository string, id int64) (spot.Runner, bool, error) {
	client, e := g.client(repository)
	if e != nil {
		return spot.Runner{}, false, e
	}
	r, e := client.Get(ctx, id)
	if errors.Is(e, githubapp.HTTPError(404)) {
		return spot.Runner{}, false, nil
	}
	if e != nil {
		return spot.Runner{}, false, e
	}
	return runner(r), true, nil
}
func (g *GitHubRunners) Remove(ctx context.Context, repository string, id int64) error {
	r, exists, e := g.Get(ctx, repository, id)
	if e != nil {
		return e
	}
	if !exists {
		return nil
	}
	if r.Busy {
		return errors.New("Spot runner still reports an assigned job")
	}
	client, e := g.client(repository)
	if e != nil {
		return e
	}
	e = client.Delete(ctx, id)
	if errors.Is(e, githubapp.HTTPError(404)) {
		return nil
	}
	return e
}

var _ spot.Registrations = (*GitHubRunners)(nil)

func (g *GitHubRunners) client(repository string) (*githubapp.Client, error) {
	if len(g.Clients) > 0 {
		if client := g.Clients[repository]; client != nil {
			return client, nil
		}
		return nil, errors.New("Spot registration repository is outside the approved scope")
	}
	if g.Client == nil {
		return nil, errors.New("Spot registration client is unavailable")
	}
	return g.Client, nil
}
