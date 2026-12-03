package awsspot

import (
	"context"
	"errors"
	"fmt"
	"sluicework/internal/githubapp"
	"sluicework/internal/spot"
	"strings"
	"sync"
	"time"
)

type GitHubRunners struct {
	Client   *githubapp.Client
	Clients  map[string]*githubapp.Client
	mu       sync.Mutex
	packages map[string]cachedRunnerPackage
}
type cachedRunnerPackage struct {
	Package spot.Package
	Expires time.Time
}

func (g *GitHubRunners) runnerPackage(ctx context.Context, client *githubapp.Client, platform, version string) (spot.Package, error) {
	key := platform + "@" + version
	g.mu.Lock()
	defer g.mu.Unlock()
	if cached, ok := g.packages[key]; ok && time.Now().Before(cached.Expires) {
		return cached.Package, nil
	}
	var p githubapp.RunnerApplication
	var e error
	if version == "" {
		p, e = client.ChecksummedLinuxRunner(ctx, platform)
	} else {
		p, e = client.ChecksummedLinuxRunnerVersion(ctx, platform, version)
	}
	if e != nil {
		return spot.Package{}, errors.New("cannot verify the official Linux runner package")
	}
	pkg := spot.Package{URL: p.DownloadURL, SHA256: p.SHA256}
	if g.packages == nil {
		g.packages = map[string]cachedRunnerPackage{}
	}
	g.packages[key] = cachedRunnerPackage{Package: pkg, Expires: time.Now().Add(15 * time.Minute)}
	return pkg, nil
}
func (g *GitHubRunners) Create(ctx context.Context, repository, name, label, platform, version string) (spot.Registration, error) {
	client, e := g.client(repository)
	if e != nil {
		return spot.Registration{}, e
	}
	pkg, e := g.runnerPackage(ctx, client, platform, version)
	if e != nil {
		return spot.Registration{}, fmt.Errorf("%w: package verification failed", spot.ErrRegistrationRejected)
	}
	grant, e := client.Create(ctx, name, []string{"Linux", strings.ToUpper(spot.RunnerArch(platform)), label})
	if e != nil {
		return spot.Registration{}, e
	}
	registered, e := client.Get(ctx, grant.Runner.ID)
	if e != nil {
		return spot.Registration{}, e
	}
	labels := map[string]bool{}
	for _, l := range registered.Labels {
		labels[strings.ToLower(l.Name)] = true
	}
	arch := spot.RunnerArch(platform)
	if !labels["self-hosted"] || !labels["linux"] || !labels[arch] || !labels[strings.ToLower(label)] || labels[map[string]string{"x64": "arm64", "arm64": "x64"}[arch]] {
		return spot.Registration{}, errors.New("new runner labels differ from the selected allocation architecture")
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
