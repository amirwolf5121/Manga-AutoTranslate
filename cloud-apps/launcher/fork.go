package main

import (
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var validRepo = regexp.MustCompile("^[A-Za-z0-9._-]{1,100}$")

func (s state) repoName() string {
	if validRepo.MatchString(s.Repo) && s.Repo != "." && s.Repo != ".." {
		return s.Repo
	}
	return project
}

func (f repository) owned(owner string) string {
	who, name, _ := strings.Cut(f.FullName, "/")
	if strings.EqualFold(who, owner) && strings.EqualFold(f.Parent.FullName, upstream) && validRepo.MatchString(name) && name != "." && name != ".." {
		return name
	}
	return ""
}



func (a *account) findFork(ctx context.Context, owner string) string {
	const q = "query($cursor:String){viewer{repositories(first:100,after:$cursor,isFork:true,ownerAffiliations:[OWNER]){nodes{nameWithOwner parent{nameWithOwner}} pageInfo{hasNextPage endCursor}}}}"
	cursor := ""
	for {
		var r struct {
			Data struct {
				Viewer struct {
					Repositories struct {
						Nodes []struct {
							NameWithOwner string
							Parent        struct{ NameWithOwner string }
						}
						PageInfo struct {
							HasNextPage bool
							EndCursor   string
						}
					}
				}
			}
		}
		args := []string{"api", "graphql", "-f", "query=" + q}
		if cursor != "" {
			args = append(args, "-f", "cursor="+cursor)
		}
		if a.call(ctx, &r, args...) != nil {
			return ""
		}
		repos := r.Data.Viewer.Repositories
		for _, node := range repos.Nodes {
			var f repository
			f.FullName = node.NameWithOwner
			f.Parent.FullName = node.Parent.NameWithOwner
			if n := f.owned(owner); n != "" {
				return n
			}
		}
		if !repos.PageInfo.HasNextPage || repos.PageInfo.EndCursor == cursor || repos.PageInfo.EndCursor == "" {
			return ""
		}
		cursor = repos.PageInfo.EndCursor
	}
}

func (a *account) selectFork(ctx context.Context, owner string) (string, error) {
	check := func(name string) (string, error) {
		var f repository
		err := a.get(ctx, "repos/"+owner+"/"+name, &f)
		return f.owned(owner), err
	}
	if cached := a.view().repoName(); cached != project {
		if n, e := check(cached); n != "" && e == nil {
			return n, nil
		} else if e != nil && e != missing {
			return "", e
		}
	}
	n, err := check(project)
	if n != "" && err == nil {
		return n, nil
	}
	if err != nil && err != missing {
		return "", err
	}
	if existing := a.findFork(ctx, owner); existing != "" {
		if n, e := check(existing); e == nil && n != "" {
			return n, nil
		}
		return "", conflict
	}
	for i := 0; i < 100; i++ {
		name := project
		if i > 0 {
			name += "-Cloud"
			if i > 1 {
				name += "-" + strconv.Itoa(i)
			}
			n, err = check(name)
			if n != "" && err == nil {
				return n, nil
			}
		}
		if err == nil {
			continue
		}
		if err != missing {
			return "", err
		}
		a.say("creatingFork#" + name)
		var made repository
		err = a.call(ctx, &made, "api", "-X", "POST", "repos/"+upstream+"/forks", "-F", "default_branch_only=true", "-f", "name="+name)
		if err == invalidRequest {
			if n, e := check(name); e == nil {
				if n != "" {
					return n, nil
				}
				continue
			}
		}
		if err != nil {
			return "", err
		}
		if alt := made.owned(owner); alt != "" {
			name = alt
		}
		for j := 0; j < 20; j++ {
			n, err = check(name)
			if err == nil && n != "" {
				return n, nil
			}
			if err != nil && err != missing {
				return "", err
			}
			if err = pause(ctx, 3*time.Second); err != nil {
				return "", err
			}
		}
		return "", missing
	}
	return "", conflict
}

const bridgePath = ".github/workflows/manga-cloud.yml"
const bridgeWorkflow = "/actions/workflows/manga-cloud.yml"



const beforeCompactBlob = "d6b3b6a6174bd0733d55e3599cd37fa67455c5d8"
const beforeClockBlob = "7bf6dd7dd62743317a0717f2402c009a784a9268"

var upgradeBridge = errors.New("Cloud workflow upgrade available")

func (a *account) checkBridge(ctx context.Context, repo, rev string) (string, error) {
	var f sourceFile
	if err := a.get(ctx, repo+"/contents/"+bridgePath+"?ref="+rev, &f); err != nil {
		return "", err
	}
	if f.SHA == beforeClockBlob || f.SHA == beforeCompactBlob {
		return f.SHA, upgradeBridge
	}
	raw, err := base64.StdEncoding.DecodeString(f.Content)
	if err != nil || string(raw) != previewTemplate {
		return "", conflict
	}
	return "", nil
}


func (a *account) compareFork(ctx context.Context, repo, base, head string) (bool, error) {
	if base == head {
		return false, nil
	}
	var comp struct {
		Status string
		Files  []struct{ Filename, Status string }
	}
	if err := a.get(ctx, repo+"/compare/"+base+"..."+head, &comp); err != nil {
		return false, err
	}
	if comp.Status == "behind" {
		return true, nil
	}
	if (comp.Status != "ahead" && comp.Status != "diverged") || len(comp.Files) != 1 || comp.Files[0].Filename != bridgePath || (comp.Files[0].Status != "added" && comp.Files[0].Status != "modified") {
		return false, conflict
	}
	if comp.Files[0].Status == "modified" {
		if _, err := a.checkBridge(ctx, repo, base); err != upgradeBridge {
			return false, conflict
		}
	}
	if _, err := a.checkBridge(ctx, repo, head); err != nil && err != upgradeBridge {
		return false, err
	}
	return comp.Status == "diverged", nil
}



type forkRevision struct {
	SHA    string
	Commit struct {
		Tree    struct{ SHA string }
		Message string
	}
	Author  struct{ Login string }
	Parents []struct{ SHA string }
}

const syncMessage = "Sync Manga Cloud release "

func (r forkRevision) release() bool {
	owner, _, _ := strings.Cut(upstream, "/")
	return r.Parents != nil && len(r.Parents) == 0 && strings.EqualFold(r.Author.Login, owner) &&
		strings.HasPrefix(r.Commit.Message, "Manga AutoTranslate ") && len(r.Commit.Tree.SHA) == 40
}

func (a *account) syncSnapshot(ctx context.Context, repo string, base, head forkRevision) (string, error) {
	if !base.release() || len(head.SHA) != 40 || strings.EqualFold(repo, "repos/"+upstream) {
		return "", conflict
	}
	
	
	if len(head.Parents) == 1 && head.Commit.Message == "Set up Manga Cloud compatibility workflow" {
		parent := head.Parents[0].SHA
		if _, err := a.compareFork(ctx, repo, parent, head.SHA); err != nil {
			return "", err
		}
		var prior forkRevision
		if err := a.get(ctx, repo+"/commits/"+parent, &prior); err != nil {
			return "", err
		}
		if prior.SHA != parent {
			return "", conflict
		}
		head.Commit = prior.Commit
		head.Author = prior.Author
		head.Parents = prior.Parents
	}
	if !head.release() {
		if len(head.Parents) != 2 || head.Commit.Message != syncMessage+head.Parents[1].SHA {
			return "", conflict
		}
		var previous forkRevision
		if err := a.get(ctx, repo+"/commits/"+head.Parents[1].SHA, &previous); err != nil {
			return "", err
		}
		if !previous.release() || previous.Commit.Tree.SHA != head.Commit.Tree.SHA {
			return "", conflict
		}
	}
	if _, err := a.workflowSource(ctx, "repos/"+upstream, base.SHA); err != nil {
		return "", err
	}
	a.say("updatingFork")
	
	
	var merged struct {
		SHA  string
		Tree struct{ SHA string }
	}
	if err := a.call(ctx, &merged, "api", "-X", "POST", repo+"/git/commits",
		"-f", "message="+syncMessage+base.SHA, "-f", "tree="+base.Commit.Tree.SHA,
		"-f", "parents[]="+head.SHA, "-f", "parents[]="+base.SHA); err != nil {
		return "", err
	}
	if len(merged.SHA) != 40 || merged.Tree.SHA != base.Commit.Tree.SHA {
		return "", conflict
	}
	if err := a.call(ctx, nil, "api", "-X", "PATCH", repo+"/git/refs/heads/main", "-f", "sha="+merged.SHA, "-F", "force=false"); err != nil {
		return "", err
	}
	return a.waitForMain(ctx, repo, head.SHA, merged.SHA)
}

func (a *account) waitForMain(ctx context.Context, repo, old, want string) (string, error) {
	for i := 0; i < 6; i++ {
		if i > 0 {
			if err := pause(ctx, time.Second); err != nil {
				return "", err
			}
		}
		var current struct{ SHA string }
		if err := a.get(ctx, repo+"/commits/main", &current); err != nil {
			return "", err
		}
		if current.SHA == old {
			continue
		}
		if len(current.SHA) != 40 || want != "" && current.SHA != want {
			return "", conflict
		}
		return current.SHA, nil
	}
	return "", conflict
}
