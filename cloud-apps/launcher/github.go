package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const project = "Manga-AutoTranslate"
const upstream = "amirwolf5122/" + project
const workflow = "/actions/workflows/manga-web.yml"

var deviceCode = regexp.MustCompile("(?i)one-time code: *([A-Z0-9]{4}-[A-Z0-9]{4})")
var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")
var origin = regexp.MustCompile("^https://[a-zA-Z0-9-]+[.]gradio[.]live$")
var username = regexp.MustCompile("^[A-Za-z0-9-]{1,39}$")
var missing = errors.New("missing")
var access = errors.New("access")
var offline = errors.New("network")
var conflict = errors.New("conflict")

func nonce() string { b := make([]byte, 16); rand.Read(b); return hex.EncodeToString(b) }

func (a *account) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, cli, args...)
	hideConsole(cmd)
	cmd.Dir = a.dir
	for _, s := range os.Environ() {
		key, _, _ := strings.Cut(s, "=")
		k := strings.ToUpper(key)
		if strings.HasPrefix(k, "GH_") || strings.HasPrefix(k, "GITHUB_") || strings.HasPrefix(k, "GIT_") || k == "NO_COLOR" {
			continue
		}
		cmd.Env = append(cmd.Env, s)
	}
	cmd.Env = append(cmd.Env, "GH_CONFIG_DIR="+a.dir, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1", "GH_NO_EXTENSION_UPDATE_NOTIFIER=1")
	return cmd
}

func (a *account) call(ctx context.Context, out any, args ...string) error {
	ctx, done := context.WithTimeout(ctx, 45*time.Second)
	defer done()
	data, err := a.command(ctx, args...).Output()
	if err != nil {
		var ex *exec.ExitError
		if errors.As(err, &ex) {
			msg := string(ex.Stderr)
			switch {
			case strings.Contains(msg, "HTTP 404"):
				return missing
			case strings.Contains(msg, "HTTP 403"), strings.Contains(msg, "HTTP 429"):
				return access
			case strings.Contains(msg, "HTTP 409"):
				return conflict
			case strings.Contains(msg, "HTTP 422"):
				return invalidRequest
			case strings.Contains(msg, "HTTP 401"), strings.Contains(msg, "gh auth login"):
				return errors.New("relogin")
			}
		}
		return offline
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return errors.New("invalidReply")
	}
	return nil
}
func (a *account) get(ctx context.Context, path string, out any) error {
	return a.call(ctx, out, "api", path)
}
func (a *account) user(ctx context.Context) (string, error) {
	var u struct{ Login string }
	if err := a.get(ctx, "user", &u); err != nil {
		return "", err
	}
	if !username.MatchString(u.Login) {
		return "", access
	}
	return u.Login, nil
}
func (a *account) login(ctx context.Context) error {
	cmd := a.command(ctx, "auth", "login", "--web", "--hostname", "github.com", "--git-protocol", "https", "--skip-ssh-key", "--scopes", "workflow")
	r, err := cmd.StderrPipe()
	if err != nil {
		return offline
	}
	cmd.Stdout = cmd.Stderr
	if cmd.Start() != nil {
		return errors.New("cli")
	}
	scan := bufio.NewScanner(r)
	var opened string
	for scan.Scan() {
		if m := deviceCode.FindStringSubmatch(ansi.ReplaceAllString(scan.Text(), "")); m != nil {
			a.update(func(s *state) { s.Code = strings.ToUpper(m[1]); s.Message = "waiting" })
			
			
			if runtime.GOOS == "windows" && opened != m[1] {
				opened = m[1]
				go func(code string) {
					if !openURL("https://github.com/login/device") && a.view().Code == code {
						a.say("noBrowser")
					}
				}(strings.ToUpper(opened))
			}
		}
	}
	if cmd.Wait() != nil {
		return errors.New("expiredCode")
	}
	name, err := a.user(ctx)
	if err != nil {
		return err
	}
	a.update(func(s *state) { s.Name = name; s.Code = ""; s.Message = "readyStart" })
	return nil
}
func (a *account) check(ctx context.Context, repo string) error {
	var p struct{ Enabled bool }
	if err := a.get(ctx, repo+"/actions/permissions", &p); err != nil {
		return err
	}
	if !p.Enabled {
		return actionsOff
	}
	return nil
}
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

type repository struct {
	FullName string `json:"full_name"`
	Parent   struct {
		FullName string `json:"full_name"`
	}
}

func (a *account) syncFork(ctx context.Context, owner string) (string, error) {
	var base, head forkRevision
	if err := a.get(ctx, "repos/"+upstream+"/commits/main", &base); err != nil {
		return "", err
	}
	if len(base.SHA) != 40 {
		return "", missing
	}
	if strings.EqualFold(owner+"/"+project, upstream) {
		a.update(func(s *state) { s.Repo = project })
		return base.SHA, nil
	}
	selected, err := a.selectFork(ctx, owner)
	if err != nil {
		return "", err
	}
	a.update(func(s *state) { s.Repo = selected })
	repo := "repos/" + owner + "/" + selected
	for i := 0; i < 8; i++ {
		err = a.get(ctx, repo+"/commits/main", &head)
		if err == nil {
			break
		}
		if err != missing || i == 7 {
			return "", err
		}
		if err = pause(ctx, 2*time.Second); err != nil {
			return "", err
		}
	}
	if len(head.SHA) != 40 {
		return "", missing
	}
	if len(head.Parents) == 2 && head.Parents[1].SHA == base.SHA &&
		head.Commit.Message == syncMessage+base.SHA && head.Commit.Tree.SHA == base.Commit.Tree.SHA && len(base.Commit.Tree.SHA) == 40 {
		return head.SHA, nil
	}
	need, err := a.compareFork(ctx, repo, base.SHA, head.SHA)
	if (err == missing || err == conflict || err == invalidRequest) && base.release() {
		return a.syncSnapshot(ctx, repo, base, head)
	}
	if err != nil || !need {
		return head.SHA, err
	}
	a.say("updatingFork")
	if err = a.call(ctx, nil, "api", "-X", "POST", repo+"/merge-upstream", "-f", "branch=main"); err != nil {
		return "", err
	}
	if head.SHA, err = a.waitForMain(ctx, repo, head.SHA, ""); err != nil {
		return "", err
	}
	need, err = a.compareFork(ctx, repo, base.SHA, head.SHA)
	if err != nil {
		return "", err
	}
	if need {
		return "", conflict
	}
	return head.SHA, nil
}

type run struct {
	ID     int64
	Title  string `json:"display_title"`
	SHA    string `json:"head_sha"`
	Status string
}
type endpoint struct {
	URL     string
	Expires int64
	Proof   string
}

func decodeEndpoint(key *rsa.PrivateKey, encrypted []byte) (endpoint, error) {
	raw, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, key, encrypted, nil)
	var e endpoint
	now := time.Now().Unix()
	if err != nil || json.Unmarshal(raw, &e) != nil || !origin.MatchString(e.URL) || e.Expires <= now || e.Expires > now+7500 || len(e.Proof) != 32 {
		return endpoint{}, errors.New("invalidSession")
	}
	return e, nil
}

func (a *account) start(ctx context.Context) error {
	name, err := a.user(ctx)
	if err != nil {
		return err
	}
	if a.view().Name != name {
		return access
	}

	a.say("checkingFork")
	sha, err := a.syncFork(ctx, name)
	if err != nil {
		return err
	}
	owner := name + "/" + a.view().repoName()
	repo := "repos/" + owner
	personal := !strings.EqualFold(owner, upstream)
	legacy, err := a.workflowSource(ctx, repo, sha)
	if err != nil {
		return err
	}
	pathWF := workflow
	if legacy {
		if !personal {
			return access
		}
		sha, err = a.ensureBridge(ctx, repo, sha)
		if err != nil {
			return err
		}
		pathWF = bridgeWorkflow
	}
	if err = a.prepareActions(ctx, repo, personal, pathWF); err != nil {
		return err
	}
	wf := repo + pathWF
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	id := nonce()
	publicKey := base64.StdEncoding.EncodeToString(pub)
	a.say("queued")
	if err = a.dispatch(ctx, wf, id, publicKey); err != nil {
		return err
	}
	var job run
	for attempts := 0; job.ID == 0; attempts++ {
		if attempts >= 30 {
			return errors.New("noRun")
		}
		if err = pause(ctx, 4*time.Second); err != nil {
			return err
		}
		var list struct {
			Runs []run `json:"workflow_runs"`
		}
		if err = a.get(ctx, wf+"/runs?event=workflow_dispatch&per_page=30", &list); err == offline {
			continue
		} else if err != nil {
			return err
		}
		for _, j := range list.Runs {
			if j.Title == "Manga Web "+id && j.SHA == sha {
				job = j
				break
			}
		}
	}
	a.update(func(s *state) { s.Run = job.ID; s.Message = "startingWeb" })
	rid := strconv.FormatInt(job.ID, 10)
	path := repo + "/actions/runs/" + rid
	for {
		if err = pause(ctx, 7*time.Second); err != nil {
			return err
		}
		if err = a.get(ctx, path, &job); err == offline {
			continue
		} else if err != nil {
			return err
		}
		if job.Status == "completed" {
			return fmt.Errorf("ended#%d", job.ID)
		}
		var items struct{ Artifacts []struct{ Name string } }
		if err = a.get(ctx, path+"/artifacts", &items); err == offline {
			continue
		} else if err != nil {
			return err
		}
		for _, it := range items.Artifacts {
			if it.Name != "manga-"+id {
				continue
			}
			dir, err := os.MkdirTemp(a.dir, "address-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			if err = a.call(ctx, nil, "run", "download", rid, "--repo", owner, "--name", it.Name, "--dir", dir); err != nil {
				continue
			}
			encrypted, err := os.ReadFile(filepath.Join(dir, "endpoint.bin"))
			if err != nil {
				return missing
			}
			e, err := decodeEndpoint(key, encrypted)
			if err != nil {
				return err
			}
			a.update(func(s *state) { s.Endpoint = e; s.Message = "webReady" })
			return nil
		}
	}
}
