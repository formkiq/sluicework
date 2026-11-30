package githubapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sluicework/internal/spot"
	"strings"
)

// SharedGroupRunners lists only the connection's explicitly restricted group.
// It never exposes registrations from unrelated organization groups.
func (c *Client) SharedGroupRunners(ctx context.Context) ([]Runner, error) {
	if c.config.WorkstationGroupID <= 0 {
		return nil, errors.New("configure a restricted private runner group")
	}
	if e := c.checkWorkstationGroup(ctx); e != nil {
		return nil, e
	}
	token, e := c.managementToken(ctx, "organization_self_hosted_runners")
	if e != nil {
		return nil, e
	}
	result := []Runner{}
	for page := 1; page <= 10; page++ {
		var out struct {
			Total   int      `json:"total_count"`
			Runners []Runner `json:"runners"`
		}
		path := fmt.Sprintf("/orgs/%s/actions/runner-groups/%d/runners?per_page=100&page=%d", strings.Split(c.config.Repository, "/")[0], c.config.WorkstationGroupID, page)
		if e = c.request(ctx, "GET", path, token, nil, &out); e != nil {
			return nil, e
		}
		if out.Total > 1000 {
			return nil, errors.New("runner group exceeds the supported size")
		}
		result = append(result, out.Runners...)
		if len(out.Runners) < 100 || page*100 >= out.Total {
			return result, nil
		}
	}
	return nil, errors.New("runner group pagination limit exceeded")
}

// ChecksummedARMRunner resolves the checksum from GitHub's official release
// asset metadata when the organization download API omits sha256_checksum.
// The public request never carries an installation token.
func (c *Client) ChecksummedARMRunner(ctx context.Context) (RunnerApplication, error) {
	return c.ChecksummedLinuxRunner(ctx, "linux-arm64")
}
func (c *Client) ChecksummedLinuxRunner(ctx context.Context, platform string) (RunnerApplication, error) {
	if !spot.ValidPlatform(platform) {
		return RunnerApplication{}, errors.New("unsupported runner package platform")
	}
	arch := spot.RunnerArch(platform)
	scope := "repository"
	if c.config.WorkstationGroupID > 0 || c.config.OrganizationRunners {
		scope = "organization"
	}
	apps, e := c.Applications(ctx, scope)
	if e != nil {
		return RunnerApplication{}, e
	}
	re := regexp.MustCompile(`^https://github\.com/actions/runner/releases/download/(v[0-9]+\.[0-9]+\.[0-9]+)/(actions-runner-linux-` + arch + `-[0-9]+\.[0-9]+\.[0-9]+\.tar\.gz)$`)
	for _, p := range apps {
		if p.OS != "linux" || p.Architecture != arch {
			continue
		}
		parts := re.FindStringSubmatch(p.DownloadURL)
		if len(parts) != 3 {
			continue
		}
		if regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(p.SHA256) {
			return p, nil
		}
		var release struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
			Assets     []struct {
				Name   string `json:"name"`
				URL    string `json:"browser_download_url"`
				Digest string `json:"digest"`
			} `json:"assets"`
		}
		if e = c.request(ctx, "GET", "/repos/actions/runner/releases/tags/"+parts[1], "", nil, &release); e != nil {
			return RunnerApplication{}, e
		}
		if release.Tag != parts[1] || release.Draft || release.Prerelease {
			return RunnerApplication{}, errors.New("invalid official runner release")
		}
		matches := 0
		for _, a := range release.Assets {
			if a.Name == parts[2] && a.URL == p.DownloadURL && regexp.MustCompile(`^sha256:[a-f0-9]{64}$`).MatchString(a.Digest) {
				matches++
				p.SHA256 = strings.TrimPrefix(a.Digest, "sha256:")
			}
		}
		if matches == 1 {
			return p, nil
		}
		return RunnerApplication{}, errors.New("official runner release did not provide one checksummed Linux asset")
	}
	return RunnerApplication{}, errors.New("no supported official Linux runner package")
}

// ChecksummedLinuxRunnerVersion resolves a reviewed image's exact runner pin.
// It deliberately does not consult the mutable current-downloads list. Public
// release metadata is requested without an installation token, before JIT.
func (c *Client) ChecksummedLinuxRunnerVersion(ctx context.Context, platform, version string) (RunnerApplication, error) {
	if !spot.ValidPlatform(platform) || len(version) > 32 || !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(version) {
		return RunnerApplication{}, errors.New("invalid pinned Linux runner release")
	}
	arch := spot.RunnerArch(platform)
	tag := "v" + version
	name := "actions-runner-linux-" + arch + "-" + version + ".tar.gz"
	expectedURL := "https://github.com/actions/runner/releases/download/" + tag + "/" + name
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := c.request(ctx, "GET", "/repos/actions/runner/releases/tags/"+tag, "", nil, &release); err != nil {
		return RunnerApplication{}, err
	}
	if release.Tag != tag || release.Draft || release.Prerelease {
		return RunnerApplication{}, errors.New("invalid pinned official runner release")
	}
	count := 0
	var result RunnerApplication
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		count++
		if asset.URL != expectedURL || !regexp.MustCompile(`^sha256:[a-f0-9]{64}$`).MatchString(asset.Digest) {
			return RunnerApplication{}, errors.New("pinned official runner asset URL or digest differs")
		}
		result = RunnerApplication{OS: "linux", Architecture: arch, DownloadURL: expectedURL, SHA256: strings.TrimPrefix(asset.Digest, "sha256:")}
	}
	if count != 1 {
		return RunnerApplication{}, errors.New("pinned official runner release requires exactly one checksummed architecture asset")
	}
	return result, nil
}
