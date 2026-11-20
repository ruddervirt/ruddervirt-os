// SPDX-License-Identifier: GPL-3.0-only

package versions

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// HTTPDoer is the interface that the GitHub release functions use to send
// HTTP requests. Tests replace it with a fake so that they do not use the
// network.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// DefaultHTTPClient is the HTTPDoer that FetchGitHubReleases and
// FetchLatestGitHubRelease use. Tests can replace it.
var DefaultHTTPClient HTTPDoer = &http.Client{Timeout: 5 * time.Second}

// GitHubRelease holds the fields of a GitHub release API response that this
// code reads. These are the tag name and the draft and prerelease flags. The
// flags remove drafts and prereleases from a release list.
type GitHubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// fetchGitHubJSON sends a GET request to url with the headers that the
// GitHub API needs, and decodes the JSON body into out. errDesc names the
// requested item in the error for an unexpected status.
func fetchGitHubJSON(url, errDesc string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "ruddervirt-setup")
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := DefaultHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s fetching %s", resp.Status, errDesc)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// FetchGitHubReleases lists all releases that GitHub returns for repo
// ("owner/name"). The list is in GitHub order, which is by publish date and
// not by version. A caller that needs version order must sort the list.
// errDesc names the requested item in the error for an unexpected status.
func FetchGitHubReleases(repo, errDesc string) ([]GitHubRelease, error) {
	var releases []GitHubRelease
	if err := fetchGitHubJSON("https://api.github.com/repos/"+repo+"/releases", errDesc, &releases); err != nil {
		return nil, err
	}
	return releases, nil
}

// FetchLatestGitHubRelease gets the latest release of repo that is not a
// draft or a prerelease. It uses the GitHub /releases/latest endpoint, which
// returns one release at most, so no sort or filter is necessary. errDesc
// names the requested item in the error for an unexpected status.
func FetchLatestGitHubRelease(repo, errDesc string) (GitHubRelease, error) {
	var rel GitHubRelease
	if err := fetchGitHubJSON("https://api.github.com/repos/"+repo+"/releases/latest", errDesc, &rel); err != nil {
		return GitHubRelease{}, err
	}
	return rel, nil
}
