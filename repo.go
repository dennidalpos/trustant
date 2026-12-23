// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// appPasswordAlphabet is deliberately alphanumeric: the value passes through
// the shell of `ops admin adduser`, so shell-significant characters would only
// create quoting hazards.
const appPasswordAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

const appPasswordLength = 20

// addOpsUser creates an OpenServerless user with every service enabled. The
// password travels in OPS_ADMIN_PASSWORD so it is not visible in the process
// list. The tasks in oplugins/ read it (OPS_ROOT, see ops_command.go).
func addOpsUser(name, email, password string) ([]byte, error) {
	cmd := opsCommand("admin", "adduser", name, email, "--all")
	cmd.Env = append(os.Environ(), "OPS_ADMIN_PASSWORD="+password)
	return cmd.CombinedOutput()
}

// generateAppPassword returns a random password for a newly created
// OpenServerless user. The browser no longer supplies one — see spec/2-repo.md.
func generateAppPassword() (string, error) {
	limit := big.NewInt(int64(len(appPasswordAlphabet)))
	out := make([]byte, appPasswordLength)
	for i := range out {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		out[i] = appPasswordAlphabet[n.Int64()]
	}
	return string(out), nil
}

// appCreations holds the names whose POST /api/repo is still running. The
// folder check alone leaves a window of several seconds (user creation, clone
// start) in which a second request for the same name passes it, and that
// request's failure cleanup would then delete the first one's repository.
var appCreations sync.Map

// cloneBare clones url into path as a bare repository.
func cloneBare(url, path string) ([]byte, error) {
	cmd, cancel := gitNetworkCommand("", "clone", "--bare", "--", url, path)
	defer cancel()
	return cmd.CombinedOutput()
}

// Version info parsed from _build.txt
var (
	appVersion string
	appBuild   string
	appBranch  string
	appStream  string
	gitBranch  = currentGitBranch
)

// opsInfoEntry is one `<key>: <value>` row of `ops -info`. The Configure page
// renders these as a table, so the key is display text, not an identifier —
// the first row's key is literally "OPS & OPS_CMD".
type opsInfoEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// ops CLI metadata, probed once at startup by probeOpsInfo. Both are empty when
// ops is missing or the probe failed, which the UI treats as "omit".
var (
	// opsInfo is an ordered slice, deliberately not a map: Go randomizes map
	// iteration, which would shuffle the Configure table between reloads.
	opsInfo  []opsInfoEntry
	opsTasks string // OPS_OLARIS, truncated to opsTasksShortLen
)

// opsTasksShortLen is how much of the OPS_OLARIS commit hash the footer shows.
// Six characters is enough to identify which tasks are in use at a glance.
const opsTasksShortLen = 6

// parseOpsInfo turns `ops -info` output into ordered key/value pairs.
//
// Every line is `KEY: VALUE`, but three properties of the real output shape the
// parsing: the first key contains spaces and an ampersand ("OPS & OPS_CMD"), so
// keys are not identifiers; values contain their own colons (OPS_REPO is a
// URL), so only the FIRST ": " may be split on; and OPS_BRANCH is routinely
// empty, so a blank value keeps its row rather than being dropped.
func parseOpsInfo(output string) []opsInfoEntry {
	var entries []opsInfoEntry
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		entries = append(entries, opsInfoEntry{Key: key, Value: strings.TrimSpace(value)})
	}
	return entries
}

// opsInfoValue returns the value for key, or "" when absent.
func opsInfoValue(entries []opsInfoEntry, key string) string {
	for _, entry := range entries {
		if entry.Key == key {
			return entry.Value
		}
	}
	return ""
}

// probeOpsInfo runs `ops -info` once at startup and caches the result.
//
// It shells out, so it must never run per request. Failure is non-fatal: ops
// may simply be absent, and the server has no business refusing to start over
// a diagnostic panel. The values stay empty and the UI omits them.
func probeOpsInfo() {
	output, err := exec.Command("ops", "-info").Output()
	if err != nil {
		log.Printf("Warning: ops -info failed, CLI details unavailable: %v", err)
		return
	}
	opsInfo = parseOpsInfo(string(output))
	olaris := opsInfoValue(opsInfo, "OPS_OLARIS")
	if len(olaris) > opsTasksShortLen {
		olaris = olaris[:opsTasksShortLen]
	}
	opsTasks = olaris
	log.Printf("Ops: %s, Tasks: %s", opsInfoValue(opsInfo, "OPS_VERSION"), opsTasks)
}

func currentGitBranch() string {
	output, err := exec.Command("git", "branch", "--show-current").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// parseVersion parses the embedded _build.txt content
func parseVersion(content string) {
	appVersion = ""
	appBuild = ""
	appBranch = ""
	appStream = ""
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Version:") {
			appVersion = strings.TrimSpace(strings.TrimPrefix(line, "Version:"))
		} else if strings.HasPrefix(line, "Build:") {
			appBuild = strings.TrimSpace(strings.TrimPrefix(line, "Build:"))
		} else if strings.HasPrefix(line, "Branch:") {
			appBranch = strings.TrimSpace(strings.TrimPrefix(line, "Branch:"))
		} else if strings.HasPrefix(line, "Stream:") {
			appStream = strings.TrimSpace(strings.TrimPrefix(line, "Stream:"))
		}
	}
	// "detached" is what the build scripts record for a checkout with no branch
	// (CI builds a tag); it names nothing, so it is not shown.
	if appBranch == "detached" {
		appBranch = ""
	}
	if appStream == "detached" {
		appStream = ""
	}
	// Development builds produced by air embed the last release metadata. When
	// Branch/Stream are absent, show the mounted repository's active branch so
	// the UI identifies the source tree actually being served. Release builds
	// always carry explicit values and never need this fallback.
	if appBranch == "" {
		appBranch = gitBranch()
	}
	if appStream == "" {
		appStream = appBranch
	}
	log.Printf("Version: %s, Build: %s, Branch: %s, Stream: %s", appVersion, appBuild, appBranch, appStream)
}

// handleVersion handles GET /api/version
func handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// The two feature flags ride along here because every page already fetches
	// /api/version on boot. See spec/0-preflight.md.
	// "tasks" is the short OPS_OLARIS hash for the footer; "opsinfo" carries the
	// full parsed `ops -info` table for the Configure page. The ops version is
	// not a separate field — it is one of the opsinfo rows.
	payload := map[string]interface{}{
		"version": fmt.Sprintf("Trustant %s", appVersion),
		"build":   appBuild,
		"branch":  appBranch,
		"stream":  appStream,
		"license": EnableLicense,
		"regolo":  EnableRegolo,
		"tasks":   opsTasks,
		"opsinfo": opsInfo,
	}
	// The endpoint is public so the login page can show the version, but the
	// ops -info table carries home paths and the branch names the build: both
	// are for a signed-in user only.
	if anonymousRequest(r) {
		delete(payload, "opsinfo")
		delete(payload, "branch")
	}
	json.NewEncoder(w).Encode(payload)
}

// Application represents a repo/application entry
type Application struct {
	Name    string `json:"name"`
	Repo    string `json:"repo"`
	ApiHost string `json:"apihost,omitempty"`
	OpsUser string `json:"opsuser,omitempty"`
	OpsRepo string `json:"opsrepo,omitempty"`
	// User is AppConfig.OpenServerlessUser: the delete dialog says what happens
	// to the OpenServerless user, or asks when it is empty.
	User string `json:"user,omitempty"`
}

func developmentApplicationURL(appName string) string {
	base, err := url.Parse(developmentAPIHost())
	if err != nil || base.Scheme == "" || base.Hostname() == "" {
		return ""
	}
	host := appName + "." + base.Hostname()
	if port := base.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	base.Host = host
	base.Path = "/"
	base.RawPath = ""
	base.RawQuery = ""
	base.Fragment = ""
	return base.String()
}

// Validation patterns
var (
	namePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]{5,19}$`)
	repoPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*/[a-zA-Z0-9_.-]+$`)
)

func handleGetRepo(w http.ResponseWriter, _ *http.Request) {
	apps := []Application{}

	// List folders in workspace
	entries, err := os.ReadDir(filepath.Join(WorkspaceDir, "workspace"))
	if err != nil {
		if os.IsNotExist(err) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(apps)
			return
		}
		http.Error(w, "Failed to read workspace directory", http.StatusInternalServerError)
		return
	}

	cfg, cfgErr := loadTrustantConfig()
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		name := entry.Name()
		// Only names an app could have been created with: every other handler
		// refuses anything else, and the UI builds markup and hostnames from
		// this list, so a directory placed there by other means is not an app.
		if !namePattern.MatchString(name) {
			continue
		}
		// Bare repos have config directly in the repo dir
		gitConfigPath := filepath.Join(WorkspaceDir, "workspace", name, "config")

		// Skip anything that is not a bare git repo
		if _, err := os.Stat(gitConfigPath); os.IsNotExist(err) {
			continue
		}

		// Read git config to get remote origin
		configData, err := os.ReadFile(gitConfigPath)
		if err != nil {
			continue
		}

		// Parse remote origin URL from git config
		repo := parseGitRemoteOrigin(string(configData))
		if repo == "" {
			continue
		}

		// Read production config from workspace config
		var apihost, opsuser, opsrepo, user string
		if cfgErr == nil && cfg.Apps != nil && cfg.Apps[name] != nil {
			apihost = cfg.Apps[name].Production["OPS_APIHOST"]
			opsuser = cfg.Apps[name].Production["OPS_USER"]
			opsrepo = cfg.Apps[name].Production["OPS_REPO"]
			user = cfg.Apps[name].OpenServerlessUser
		}

		apps = append(apps, Application{
			Name:    name,
			Repo:    repo,
			ApiHost: apihost,
			OpsUser: opsuser,
			OpsRepo: opsrepo,
			User:    user,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(apps)
}

func parseGitRemoteOrigin(configContent string) string {
	lines := strings.Split(configContent, "\n")
	inRemoteOrigin := false

	for _, line := range lines {
		line = strings.TrimSpace(line)

		if line == "[remote \"origin\"]" {
			inRemoteOrigin = true
			continue
		}

		if inRemoteOrigin {
			if strings.HasPrefix(line, "[") {
				break
			}

			if strings.HasPrefix(line, "url = ") {
				url := strings.TrimPrefix(line, "url = ")
				return extractRepoFromURL(url)
			}
		}
	}
	return ""
}

// isSafePathSegment reports whether name can be used as a single directory
// name below the workspace or workbench: no separators, no dot segments.
func isSafePathSegment(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00") && filepath.Base(name) == name
}

// getAppRepo returns the repo (org/name) for a given app by reading its git remote origin
func getAppRepo(name string) string {
	if !isSafePathSegment(name) {
		return ""
	}
	// Try bare repo config first
	gitConfigPath := filepath.Join(WorkspaceDir, "workspace", name, "config")
	if _, err := os.Stat(gitConfigPath); os.IsNotExist(err) {
		// Try non-bare repo
		gitConfigPath = filepath.Join(WorkspaceDir, "workspace", name, ".git", "config")
	}
	data, err := os.ReadFile(gitConfigPath)
	if err != nil {
		return ""
	}
	return parseGitRemoteOrigin(string(data))
}

func extractRepoFromURL(url string) string {
	// Handle git@github.com:user/repo.git format
	if strings.HasPrefix(url, "git@") {
		parts := strings.SplitN(url, ":", 2)
		if len(parts) == 2 {
			url = parts[1]
		}
	}

	// Handle https://github.com/user/repo.git format
	url = strings.TrimPrefix(url, "https://github.com/")
	url = strings.TrimPrefix(url, "http://github.com/")

	// Remove .git suffix
	url = strings.TrimSuffix(url, ".git")

	// Extract last two parts (user/repo)
	parts := strings.Split(url, "/")
	if len(parts) >= 2 {
		return parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return url
}

func handlePostRepo(w http.ResponseWriter, r *http.Request) {
	creation, failed := readAppCreation(r)
	if failed != nil {
		failed.write(w)
		return
	}

	if _, running := appCreations.LoadOrStore(creation.name, true); running {
		http.Error(w, "An application with this name is already being created", http.StatusConflict)
		return
	}
	defer appCreations.Delete(creation.name)

	if failed := creation.lookupGitHub(r.Context()); failed != nil {
		failed.write(w)
		return
	}
	if failed := creation.checkNameIsFree(r.Context()); failed != nil {
		failed.write(w)
		return
	}

	// Once the user exists, a step that fails removes it and the clone before it
	// returns (rollback).
	if failed := creation.createUser(); failed != nil {
		failed.write(w)
		return
	}
	if failed := creation.cloneRepository(); failed != nil {
		failed.write(w)
		return
	}
	if failed := creation.selectDefaultBranch(); failed != nil {
		failed.write(w)
		return
	}
	if failed := creation.convertLovable(); failed != nil {
		failed.write(w)
		return
	}
	creation.bindStarterPreview()
	if failed := creation.saveConfig(); failed != nil {
		failed.write(w)
		return
	}

	creation.refreshShared()
	result := creation.result(creation.missingEnv())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(result)
}

// createFailure is the answer to a POST /api/repo that failed.
type createFailure struct {
	status  int
	message string
}

func (f *createFailure) write(w http.ResponseWriter) {
	http.Error(w, f.message, f.status)
}

// appCreation is one POST /api/repo: the validated request, then what its steps
// found out and created.
type appCreation struct {
	name          string
	repo          string
	templates     string // normalized; empty for the global default
	lovable       bool
	lovableBranch string
	workspacePath string

	githubLogin       string            // set by lookupGitHub
	managedRepository *githubRepository // set by lookupGitHub, nil without a managed account
	password          string            // set by createUser
	defaultBranch     string            // set by cloneRepository and selectDefaultBranch
	lovableSummary    *lovableReport    // set by convertLovable
}

// readAppCreation decodes and validates the request. It creates nothing.
func readAppCreation(r *http.Request) (*appCreation, *createFailure) {
	var req struct {
		Name string `json:"name"`
		Repo string `json:"repo"`
		// Password is accepted for backwards compatibility but ignored: the
		// password is always generated here.
		Password string `json:"password"`
		// Templates is the starter's notebook/templates repository. Empty means
		// the app inherits the global notebook.repository default.
		Templates string `json:"templates"`
		// Source "lovable" clones a Lovable project and converts it
		// (spec/21-lovable.md); Repo may then be a URL and carry @branch.
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, &createFailure{http.StatusBadRequest, "Invalid JSON"}
	}
	lovable := req.Source == "lovable"
	lovableBranch := ""
	if req.Source != "" && !lovable {
		return nil, &createFailure{http.StatusBadRequest, "Unknown source"}
	}
	if lovable {
		repo, branch, err := parseLovableRepo(req.Repo)
		if err != nil {
			return nil, &createFailure{http.StatusBadRequest, err.Error()}
		}
		req.Repo, lovableBranch = repo, branch
		// A Lovable app gets the conversion notebook, not a starter catalog.
		req.Templates = ""
	}

	// Validate name: alphanumeric, starts with letter, 6-20 characters
	if !namePattern.MatchString(req.Name) {
		return nil, &createFailure{http.StatusBadRequest, "Name must be alphanumeric, start with a letter, and be 6-20 characters long"}
	}
	// The app is served on <name>.<domain>, where the fixed hosts come first.
	// Only creation refuses them, so an app that already has such a name can
	// still be opened and deleted.
	if routingLabels[strings.ToLower(req.Name)] {
		return nil, &createFailure{http.StatusBadRequest, fmt.Sprintf("The name %q is reserved by Trustant. Please choose a different name.", req.Name)}
	}

	// Validate repo format: user/path
	if !repoPattern.MatchString(req.Repo) {
		return nil, &createFailure{http.StatusBadRequest, "Repo must be in format user/path"}
	}

	// Validate the optional starter templates repository up front, so a bad
	// value fails before any user or clone is created.
	appTemplates := ""
	if strings.TrimSpace(req.Templates) != "" {
		normalized, err := normalizeNotebookRepository(req.Templates)
		if err != nil {
			return nil, &createFailure{http.StatusBadRequest, "Invalid templates repository: " + err.Error()}
		}
		appTemplates = normalized
	}

	return &appCreation{
		name:          req.Name,
		repo:          req.Repo,
		templates:     appTemplates,
		lovable:       lovable,
		lovableBranch: lovableBranch,
		workspacePath: filepath.Join(WorkspaceDir, "workspace", req.Name),
	}, nil
}

// lookupGitHub resolves managed GitHub metadata before creating an
// OpenServerless user.
// WHY: an inaccessible private repository must not leave partially-created
// local users, and the browser must never receive a token to perform this
// validation itself.
func (c *appCreation) lookupGitHub(ctx context.Context) *createFailure {
	githubCtx, githubCancel := context.WithTimeout(ctx, managedGitHubCommandTimeout)
	defer githubCancel()
	githubStatus := getManagedGitHubStatus(githubCtx)
	c.githubLogin = githubStatus.Login
	if !githubStatus.Authenticated {
		return nil
	}
	if err := ensureManagedGitHubCredentials(); err != nil {
		return &createFailure{http.StatusBadGateway, err.Error()}
	}
	details, err := lookupManagedGitHubRepository(githubCtx, c.repo)
	if err != nil {
		return &createFailure{http.StatusBadGateway, err.Error()}
	}
	c.managedRepository = &details
	return nil
}

// userCheckTimeout bounds the question to the cluster in checkNameIsFree: the
// user is waiting, and a cluster that does not answer must not hold the request.
// A variable so tests can shorten it.
var userCheckTimeout = 30 * time.Second

// checkNameIsFree refuses a name used by an app of this Trustant or by a user of
// the cluster, and any name while the cluster cannot say.
func (c *appCreation) checkNameIsFree(ctx context.Context) *createFailure {
	// Check if workspace folder already exists
	if _, err := os.Stat(c.workspacePath); err == nil {
		return &createFailure{http.StatusConflict, "Workspace folder already exists"}
	}

	// The app's OpenServerless user is named after the app. An existing one
	// belongs to another app, possibly of another Trustant on the same
	// cluster: reusing it would let both overwrite each other's actions and
	// data, so the name is refused before anything is created (upstream #270).
	// Without an answer the name may be taken, so that refuses it too.
	checkCtx, cancel := context.WithTimeout(ctx, scaledTimeout(userCheckTimeout))
	defer cancel()
	exists, err := openServerlessUserExists(checkCtx, c.name)
	if err != nil {
		detail := ""
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			detail = strings.TrimSpace(string(exit.Stderr))
		}
		log.Printf("Not creating app %s: %s (%v), output: %s", c.name, err, checkCtx.Err(), detail)
		return &createFailure{http.StatusServiceUnavailable, fmt.Sprintf("Could not check whether the app name %q is free, because the cluster did not answer. Nothing was created. Try again when the cluster is reachable.", c.name)}
	}
	if exists {
		return &createFailure{http.StatusConflict, fmt.Sprintf("App name %q is already in use on this cluster. Choose another name.", c.name)}
	}
	return nil
}

// createUser creates the user with a server-generated password; the browser
// never supplies one.
func (c *appCreation) createUser() *createFailure {
	localPassword, err := generateAppPassword()
	if err != nil {
		return &createFailure{http.StatusInternalServerError, "Failed to generate password"}
	}
	email := c.name + "@n7s.co"
	if output, err := addOpsUser(c.name, email, localPassword); err != nil {
		log.Printf("Failed to add user: %s, output: %s", err, string(output))
		c.undoPartialUser(localPassword)
		return &createFailure{http.StatusInternalServerError, fmt.Sprintf("Failed to create user: %s", string(output))}
	}
	c.password = localPassword
	return nil
}

// undoPartialUser removes what a failed adduser left of the user.
// WHY: deleting a user empties its namespace for good, and the name can belong
// to another Trustant that took it after the check before the creation. Only a
// user with the password just generated is ours.
func (c *appCreation) undoPartialUser(password string) {
	output, err := opsCommand("util", "kubeget", "whiskuser/"+c.name, ".spec.password").Output()
	if err != nil {
		log.Printf("Not deleting user %s after its failed creation: it does not exist or cannot be read: %s", c.name, err)
		return
	}
	if strings.TrimSpace(string(output)) != password {
		log.Printf("Not deleting user %s after its failed creation: this creation did not write it", c.name)
		return
	}
	if output, err := opsCommand("admin", "deleteuser", c.name).CombinedOutput(); err != nil {
		log.Printf("Warning: failed to delete user %s after its failed creation: %s, output: %s", c.name, err, string(output))
	}
}

// rollback removes the user and the clone of a creation that failed.
func (c *appCreation) rollback() {
	opsCommand("admin", "deleteuser", c.name).Run()
	os.RemoveAll(c.workspacePath)
}

// cloneRepository clones the repo as bare. Managed accounts use only their
// isolated HTTPS credential helper; disconnected installations preserve
// SSH/public HTTPS.
func (c *appCreation) cloneRepository() *createFailure {
	homeDir, _ := os.UserHomeDir()
	sshKeyPath := filepath.Join(homeDir, ".ssh", "id_ed25519")
	cloned := false
	cloneOutput := ""
	if c.managedRepository != nil {
		output, err := cloneBare(c.managedRepository.CloneURL, c.workspacePath)
		cloneOutput = string(output)
		if err == nil {
			cloned = true
			c.defaultBranch = c.managedRepository.DefaultBranch
		}
	} else if _, err := os.Stat(sshKeyPath); err == nil {
		repoURL := fmt.Sprintf("git@github.com:%s", c.repo)
		if output, err := cloneBare(repoURL, c.workspacePath); err != nil {
			log.Printf("SSH clone failed, falling back to HTTPS: %s, output: %s", err, string(output))
			cloneOutput = string(output)
			os.RemoveAll(c.workspacePath)
		} else {
			cloned = true
		}
	}
	if !cloned && c.managedRepository == nil {
		repoURL := fmt.Sprintf("https://github.com/%s", c.repo)
		if output, err := cloneBare(repoURL, c.workspacePath); err != nil {
			cloneOutput = string(output)
		} else {
			cloned = true
		}
	}
	if !cloned {
		c.rollback()
		log.Printf("Failed to clone repo: %s", strings.TrimSpace(cloneOutput))
		return &createFailure{http.StatusInternalServerError, "Failed to clone repository: " + strings.TrimSpace(cloneOutput)}
	}
	return nil
}

// selectDefaultBranch points HEAD of the clone at the branch asked for with a
// Lovable project, else at the default branch GitHub reported. Without either
// the clone keeps its own.
func (c *appCreation) selectDefaultBranch() *createFailure {
	if c.lovableBranch != "" {
		if !bareHasBranch(c.workspacePath, c.lovableBranch) {
			c.rollback()
			return &createFailure{http.StatusBadRequest, fmt.Sprintf("Branch %q not found in %s", c.lovableBranch, c.repo)}
		}
		c.defaultBranch = c.lovableBranch
	}
	if c.defaultBranch != "" {
		headCmd := gitCommand(c.workspacePath, "symbolic-ref", "HEAD", "refs/heads/"+c.defaultBranch)
		if output, err := headCmd.CombinedOutput(); err != nil {
			c.rollback()
			log.Printf("Failed to preserve repository default branch: %s", string(output))
			return &createFailure{http.StatusInternalServerError, "Failed to preserve repository default branch"}
		}
	}
	return nil
}

// convertLovable converts the deterministic phases of a Lovable project and
// commits them into the bare repository before the app is registered. A
// repository without Lovable markers is rejected and leaves nothing behind.
// Does nothing for other sources.
func (c *appCreation) convertLovable() *createFailure {
	if !c.lovable {
		return nil
	}
	branch := c.defaultBranch
	if branch == "" {
		branch = bareDefaultBranch(c.workspacePath)
	}
	report, err := importLovableIntoWorkspace(c.workspacePath, branch, c.name)
	if err != nil {
		c.rollback()
		status := http.StatusInternalServerError
		msg := "Lovable conversion failed: " + err.Error()
		if errors.Is(err, errNotLovable) {
			status = http.StatusUnprocessableEntity
			msg = err.Error()
		}
		log.Printf("Lovable import of %s failed: %s", c.repo, err)
		return &createFailure{status, msg}
	}
	c.lovableSummary = report
	return nil
}

// bindStarterPreview binds the preview of a published starter, which exposes it,
// to loopback before the first launch. Best effort, launch still warns if the
// port is exposed.
func (c *appCreation) bindStarterPreview() {
	if !c.lovable && isStarterRepo(c.repo) {
		if err := bindStarterViteToLoopback(c.workspacePath, c.name); err != nil {
			log.Printf("Warning: failed to bind the starter preview of %s to loopback: %s", c.name, err)
		}
	}
}

// saveConfig stores the password and initial config in workspace trustant.json.
func (c *appCreation) saveConfig() *createFailure {
	if err := updateWorkspaceConfig(func(wsCfg *trustantConfig) error {
		if wsCfg.Apps == nil {
			wsCfg.Apps = make(map[string]*AppConfig)
		}
		wsCfg.Apps[c.name] = &AppConfig{Password: c.password, Templates: c.templates, OpenServerlessUser: userCreated}
		if c.lovable {
			wsCfg.Apps[c.name].Source = "lovable"
			wsCfg.Apps[c.name].Bootstrap = lovableBootstrapNotebook
		}
		return nil
	}); err != nil {
		// Without its config entry the app has no stored password and no record
		// of the OpenServerless user it owns: a 201 would leave an app that
		// fails at launch and whose delete keeps the user. Undo it instead.
		log.Printf("Failed to save the config of %s: %s", c.name, err)
		c.rollback()
		return &createFailure{http.StatusInternalServerError, "Failed to save the app configuration: " + err.Error()}
	}
	return nil
}

// refreshShared resolves the shared variables a newly installed app may itself
// declare, so they are in the pool before the missing-variable check, and so
// another app can consume them without waiting for this one to be launched.
// A no-op when the app has no workbench yet, which is the common case.
func (c *appCreation) refreshShared() {
	unlock := lockRuntimeLifecycle("import shared variables " + c.name)
	defer unlock()
	if _, err := refreshSharedWhileEditing("create", c.name); err != nil {
		log.Printf("Warning: failed to resolve shared variables for %s: %s", c.name, err)
	}
}

// missingEnv returns the variables the pool cannot resolve. A cloned repo
// declares what it imports in .env.dist. Report the ones the pool cannot
// resolve, so the UI can open the Import tab immediately rather than letting the
// user discover them at launch. Nothing is seeded into the app config: an
// unresolved import belongs to .env.dist, and the env editor holds only
// variables that have a value (spec/19-import.md).
func (c *appCreation) missingEnv() []string {
	var missingEnv []string
	if pending, err := pendingImports(c.name); err != nil {
		log.Printf("Warning: failed to resolve imports: %s", err)
	} else {
		for _, r := range pending {
			missingEnv = append(missingEnv, r.Name)
		}
	}
	return missingEnv
}

// result is the created application with optional warning.
func (c *appCreation) result(missingEnv []string) map[string]interface{} {
	result := map[string]interface{}{
		"name": c.name,
		"repo": c.repo,
	}
	if len(missingEnv) > 0 {
		result["missing_env"] = missingEnv
	}
	if c.defaultBranch != "" {
		result["default_branch"] = c.defaultBranch
	}
	if c.managedRepository != nil {
		result["github_account"] = c.githubLogin
	}
	if c.lovableSummary != nil {
		result["source"] = "lovable"
		result["report_summary"] = map[string]interface{}{
			"applied": c.lovableSummary.Applied,
			"flagged": c.lovableSummary.Flagged,
		}
	}
	return result
}

// Values of AppConfig.OpenServerlessUser. New apps are always userCreated
// (an existing user is refused with 409); userAdopted remains for apps created
// before that change, whose delete keeps the user.
const (
	userCreated = "created"
	userAdopted = "adopted"
)

// appUserOwnership returns how app got its OpenServerless user, or "" when that
// was not recorded (an app created before it was, or an unreadable config).
func appUserOwnership(app string) string {
	cfg, err := loadWorkspaceConfig()
	if err != nil || cfg.Apps[app] == nil {
		return ""
	}
	return cfg.Apps[app].OpenServerlessUser
}

func handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		// DeleteUser answers, for an app whose user ownership was not recorded,
		// whether its OpenServerless user goes too. Ignored otherwise.
		DeleteUser *bool `json:"delete_user"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Name == "" {
		http.Error(w, "Name is required", http.StatusBadRequest)
		return
	}

	// Validate name format to prevent path traversal
	if !namePattern.MatchString(req.Name) {
		http.Error(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	unlock := lockRuntimeLifecycle("delete app " + req.Name)
	defer unlock()

	workspacePath := filepath.Join(WorkspaceDir, "workspace", req.Name)
	if _, err := os.Stat(workspacePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "Application not found", http.StatusNotFound)
			return
		}
		log.Printf("Delete %s: failed to inspect workspace: %v", req.Name, err)
		http.Error(w, "Could not inspect the application repository", http.StatusInternalServerError)
		return
	}

	fail := func(status int, message string, err error) {
		log.Printf("Delete %s: %s: %v", req.Name, message, err)
		http.Error(w, message, status)
	}

	// WHY: an app adopts an OpenServerless user that already has its name, and
	// deleting the user empties its namespace for good (ops admin deleteuser).
	// Only a user Trustant created goes with the app.
	deleteUser := false
	switch appUserOwnership(req.Name) {
	case userCreated:
		deleteUser = true
	case userAdopted:
	default:
		if req.DeleteUser == nil {
			http.Error(w, fmt.Sprintf("Choose whether to delete the OpenServerless user %s with its actions, or keep it.", req.Name), http.StatusConflict)
			return
		}
		deleteUser = *req.DeleteUser
	}

	if err := stopRuntimeForDeletion(req.Name); err != nil {
		fail(http.StatusConflict, "Runtime cleanup could not be completed. Local application data is available for retry.", err)
		return
	}
	if deleteUser {
		if err := deleteOpenServerlessUser(r.Context(), req.Name); err != nil {
			fail(http.StatusBadGateway, "OpenServerless user cleanup failed. Local application data is available for retry.", err)
			return
		}
	} else {
		log.Printf("Delete %s: keeping its OpenServerless user", req.Name)
	}

	workbenchPath := filepath.Join(WorkbenchDir, req.Name)
	if err := os.RemoveAll(workbenchPath); err != nil {
		fail(http.StatusInternalServerError, "OpenServerless cleanup completed. Workbench removal failed. Retry deletion.", err)
		return
	}
	if err := removeRuntimeLogDir(req.Name); err != nil {
		fail(http.StatusInternalServerError, "OpenServerless and workbench cleanup completed. Runtime log removal failed. Retry deletion.", err)
		return
	}

	// Keep the bare repository visible until the other cleanup steps finish,
	// so the user can retry partial failures from the app list.
	if err := updateWorkspaceConfig(func(cfg *trustantConfig) error {
		pruned := pruneSharedPool(cfg, req.Name)
		_, hasApp := cfg.Apps[req.Name]
		if !hasApp && pruned == 0 && cfg.Current != req.Name {
			return errWorkspaceConfigUnchanged
		}
		delete(cfg.Apps, req.Name)
		if cfg.Current == req.Name {
			cfg.Current = ""
		}
		return nil
	}); err != nil {
		fail(http.StatusInternalServerError, "OpenServerless and workbench cleanup completed. Configuration cleanup failed. Retry deletion.", err)
		return
	}
	if err := os.RemoveAll(workspacePath); err != nil {
		fail(http.StatusInternalServerError, "OpenServerless, workbench and configuration cleanup completed. Repository removal failed. Retry deletion.", err)
		return
	}

	if !deleteUser {
		writeJSON(w, map[string]string{"message": fmt.Sprintf(
			"Application deleted. The OpenServerless user %s was kept, with its actions and data.", req.Name)})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stopRuntimeForDeletion runs under the lifecycle lock. It leaves the current
// process group alone when the application being deleted does not own it.
func stopRuntimeForDeletion(app string) error {
	current, err := readCurrentApp()
	if errors.Is(err, os.ErrNotExist) || (err == nil && current != app) {
		return nil
	}
	if err != nil {
		return err
	}
	pgid, err := readPgid()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if processGroupAlive(pgid) {
		workbenchPath, err := canonicalWorkbenchPath(app)
		if err != nil {
			return err
		}
		if !managedRuntimeOwnsGroup(app, workbenchPath, pgid) {
			return fmt.Errorf("cannot verify ownership of process group %d", pgid)
		}
		if err := killPgid(pgid); err != nil {
			return err
		}
	}
	for _, path := range []string{getPgidFile(), getCurrentFile()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return updateWorkspaceConfig(func(cfg *trustantConfig) error {
		if cfg.Current != app {
			return errWorkspaceConfigUnchanged
		}
		cfg.Current = ""
		return nil
	})
}

// deleteOpenServerlessUser rechecks the cluster before retrying because the
// command can remove the user before reporting an error.
func deleteOpenServerlessUser(ctx context.Context, app string) error {
	const attempts = 3
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(500 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		exists, err := openServerlessUserExists(ctx, app)
		if err != nil {
			if attempt == attempts-1 {
				return errors.Join(lastErr, err)
			}
			lastErr = err
			continue
		}
		if !exists {
			return nil
		}
		if err := exec.CommandContext(ctx, "ops", "admin", "deleteuser", app).Run(); err != nil {
			lastErr = fmt.Errorf("delete OpenServerless user: %w", err)
			continue
		}
		return nil
	}
	exists, err := openServerlessUserExists(ctx, app)
	if err == nil && !exists {
		return nil
	}
	return errors.Join(lastErr, err)
}

// openServerlessUserExists tells a user that is not there (false, nil) from a
// cluster that cannot be asked (an error).
func openServerlessUserExists(ctx context.Context, app string) (bool, error) {
	probe := exec.CommandContext(ctx, "ops", "util", "kubectl", "--", "get", "wsku/"+app, "--ignore-not-found", "-o", "name")
	probe.WaitDelay = opsWaitDelay // a kubectl that outlives ops keeps the pipe open
	output, err := probe.Output()
	if err != nil {
		return false, fmt.Errorf("check OpenServerless user: %w", err)
	}
	return strings.TrimSpace(string(output)) != "", nil
}

func handleRepo(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleGetRepo(w, r)
	case http.MethodPost:
		handlePostRepo(w, r)
	case http.MethodDelete:
		handleDeleteRepo(w, r)
	default:
		methodNotAllowed(w, http.MethodGet, http.MethodPost, http.MethodDelete)
	}
}

func handleUpload(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	// Parse multipart form (max 32MB)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		// A chunked body over maxUploadBody is cut by limitBody's MaxBytesReader
		// and surfaces here; anything else is a malformed request, not a
		// server fault.
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "Failed to parse multipart form", http.StatusBadRequest)
		return
	}
	// net/http removes the temporary files only from its own *Request; the auth
	// middleware passes a copy, so they must be removed here.
	defer r.MultipartForm.RemoveAll()

	// Get the name field
	name := r.FormValue("name")
	if name == "" {
		http.Error(w, "Name field is required", http.StatusBadRequest)
		return
	}

	// Validate name format to prevent path traversal
	if !namePattern.MatchString(name) {
		http.Error(w, "Invalid name format", http.StatusBadRequest)
		return
	}

	// Check if workbench folder exists
	workbenchPath := filepath.Join(WorkbenchDir, name)
	if _, err := os.Stat(workbenchPath); os.IsNotExist(err) {
		http.Error(w, "Application not found", http.StatusNotFound)
		return
	}

	// Get the file from the form
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "File field is required", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Extract filename and remove any path components
	filename := filepath.Base(header.Filename)
	if filename == "" || filename == "." || filename == ".." {
		http.Error(w, "Invalid filename", http.StatusBadRequest)
		return
	}

	// Create upload directory if necessary
	uploadDir := filepath.Join(workbenchPath, "upload")
	if err := os.MkdirAll(uploadDir, 0755); err != nil {
		http.Error(w, "Failed to create upload directory", http.StatusInternalServerError)
		return
	}

	// Create the destination file
	destPath := filepath.Join(uploadDir, filename)
	destFile, err := openWorkbenchFile(workbenchPath, "upload/"+filename, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		if errors.Is(err, errUnsafeWrite) {
			http.Error(w, "Invalid destination", http.StatusBadRequest)
			return
		}
		http.Error(w, "Failed to create destination file", http.StatusInternalServerError)
		return
	}
	defer destFile.Close()

	// Copy the uploaded file to the destination
	if _, err := io.Copy(destFile, file); err != nil {
		http.Error(w, "Failed to save uploaded file", http.StatusInternalServerError)
		return
	}
	// Close explicitly: a write error reported only at close (full disk,
	// network filesystem) would otherwise return 200 for a truncated file.
	if err := destFile.Close(); err != nil {
		http.Error(w, "Failed to finish saving uploaded file", http.StatusInternalServerError)
		return
	}

	// Return the absolute path of the uploaded file
	absPath, err := filepath.Abs(destPath)
	if err != nil {
		http.Error(w, "Failed to get absolute path", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(absPath))
}
