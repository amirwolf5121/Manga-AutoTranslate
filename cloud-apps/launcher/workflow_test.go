package main

import (
	"context"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func fakeCLI(t *testing.T, script string) *account {
	t.Helper()
	old := cli
	t.Cleanup(func() { cli = old })
	cli = t.TempDir() + "/gh"
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nset -eu\necho \"$*\" >> requests\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return &account{dir: t.TempDir()}
}

func requests(t *testing.T, a *account) string {
	t.Helper()
	b, err := os.ReadFile(a.dir + "/requests")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnablePersonalFork(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
   "api repos/me/Manga-AutoTranslate/actions/permissions") echo '{"enabled":false}' ;;
   "api -X PUT repos/me/Manga-AutoTranslate/actions/permissions -F enabled=true") touch enabled ;;
   "api repos/me/Manga-AutoTranslate/actions/workflows/manga-web.yml") test -f enabled; echo '{"state":"active"}' ;;
   *) exit 2 ;;
 esac`)
	if err := a.prepareActions(context.Background(), "repos/me/"+project, true, workflow); err != nil {
		t.Fatal(err)
	}
	if strings.Count(requests(t, a), "enabled=true") != 1 {
		t.Fatal("unexpected permission change")
	}
}
func TestWorkflowRegistrationAfter404(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
   *actions/permissions) echo '{"enabled":true}' ;;
   *actions/workflows/manga-web.yml) if [ -e registered ];then echo '{"state":"active"}';else echo 'HTTP 404' >&2;exit 1;fi ;;
   *actions/permissions*enabled=true) touch registered ;;
   *) exit 2 ;;
 esac`)
	if err := a.prepareActions(context.Background(), "repos/me/"+project, true, workflow); err != nil {
		t.Fatal(err)
	}
}
func TestRespectPermissions(t *testing.T) {
	for _, test := range []struct {
		response string
		personal bool
	}{
		{`echo '{"enabled":false}'`, false},
		{`echo 'HTTP 403' >&2;exit 1`, true},
		{`case "$*" in *actions/permissions) echo '{"enabled":true}';; *) echo '{"state":"disabled_manually"}';; esac`, true},
	} {
		a := fakeCLI(t, test.response)
		if err := a.prepareActions(context.Background(), "repos/me/"+project, test.personal, workflow); err == nil {
			t.Fatal("expected blocked")
		}
		if strings.Contains(requests(t, a), " -X ") {
			t.Fatal("must not change explicit policy")
		}
	}
}
func TestLegacyWorkflow(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
   *"manga-web.yml?ref="*) echo '{"sha":"c213883c0894f282ef93fc47f233a52e50be995b"}' ;;
   *"PUT repos/me/Manga-AutoTranslate/contents/"*) echo '{"commit":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}';;
   *"manga-cloud.yml?ref=aa"*) echo 'HTTP 404' >&2;exit 1;;
   *"manga-cloud.yml?ref=bb"*) echo '{"content":"`+base64.StdEncoding.EncodeToString([]byte(previewTemplate))+`"}';;
   *"/compare/"*) echo '{"status":"ahead","files":[{"filename":".github/workflows/manga-cloud.yml","status":"added"}]}';;
   *"dispatches"*) ;;
   *) exit 2 ;;
 esac`)
	repo := "repos/me/" + project
	ctx := context.Background()
	sha := strings.Repeat("a", 40)
	if old, e := a.workflowSource(ctx, repo, sha); !old || e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		rev, err := a.ensureBridge(ctx, repo, sha)
		if err != nil || rev != strings.Repeat("b", 40) {
			t.Fatal(err)
		}
		sha = rev
		if e := a.dispatch(ctx, repo+bridgeWorkflow, nonce(), "pub"); e != nil {
			t.Fatal(e)
		}
	}
	calls := requests(t, a)
	if strings.Contains(calls, "git/ref") || strings.Count(calls, "branch=main") != 1 || strings.Count(calls, "manga-cloud.yml/dispatches -f ref=main") != 2 {
		t.Fatal("unexpected branch operations")
	}
}
func TestCurrentWorkflow(t *testing.T) {
	raw := base64.StdEncoding.EncodeToString([]byte("cloud_session:\ncloud_pub:\n"))
	a := fakeCLI(t, "echo '{\"content\":\""+raw+"\"}'")
	repo := "repos/me/" + project
	ctx := context.Background()
	if old, err := a.workflowSource(ctx, repo, "rev"); err != nil || old {
		t.Fatal(err)
	}
	if err := a.dispatch(ctx, repo+workflow, "id", "pub"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(requests(t, a), "ref=main -f inputs[web_minutes]=120 -f inputs[cloud_session]=id -f inputs[cloud_pub]=pub") {
		t.Fatal("new schema")
	}
}
func TestKeepExistingFiles(t *testing.T) {
	a := fakeCLI(t, `echo '{"content":"dXNlcg=="}'`)
	if _, e := a.ensureBridge(context.Background(), "repos/me/"+project, "rev"); e != conflict {
		t.Fatal(e)
	}
	if strings.Contains(requests(t, a), "PUT") {
		t.Fatal("changed user file")
	}
}
func TestCollision(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
  *"graphql"*) echo '{}' ;;
  *"POST"*"name=Manga-AutoTranslate-Cloud-2") touch made;echo '{}';;
  *"repos/me/Manga-AutoTranslate-Cloud-2")
  if [ -e made ];then echo '{"full_name":"me/Manga-AutoTranslate-Cloud-2","parent":{"full_name":"amirwolf5122/Manga-AutoTranslate"}}';else echo 'HTTP 404' >&2;exit 1;fi ;;
  *"repos/me/Manga-AutoTranslate"|*"repos/me/Manga-AutoTranslate-Cloud") echo '{"full_name":"me/unrelated"}';;
  *"commits/main") echo '{"sha":"1111111111111111111111111111111111111111"}';;
  *) exit 1;;
 esac`)
	for i := 0; i < 2; i++ {
		if _, e := a.syncFork(context.Background(), "me"); e != nil || a.view().Repo != project+"-Cloud-2" {
			t.Fatal(e)
		}
	}
	if strings.Count(requests(t, a), "-X POST") != 1 {
		t.Fatal("unnecessary fork")
	}
}
func TestRenamedFork(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
  *"graphql"*) echo '{"data":{"viewer":{"repositories":{"nodes":[{"nameWithOwner":"me/custom","parent":{"nameWithOwner":"amirwolf5122/Manga-AutoTranslate"}}]}}}}';;
  *"repos/me/custom") echo '{"full_name":"me/custom","parent":{"full_name":"amirwolf5122/Manga-AutoTranslate"}}';;
  *) echo 'HTTP 404' >&2;exit 1;;
 esac`)
	if n, e := a.selectFork(context.Background(), "me"); e != nil || n != "custom" {
		t.Fatal(e)
	}
	if strings.Contains(requests(t, a), "-X") {
		t.Fatal("unnecessary write")
	}
}

func TestOnlyEnableWebOnDisabledFork(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
   *actions/permissions) echo '{"enabled":true}' ;;
   *actions/workflows/manga-web.yml)
      if [ -e registered ];then echo '{"state":"active"}';else echo '{"state":"disabled_fork"}';fi ;;
   *actions/workflows/manga-web.yml/enable) touch registered ;;
   *) exit 2 ;;
 esac`)
	if err := a.prepareActions(context.Background(), "repos/me/"+project, true, workflow); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(requests(t, a), "enabled=true") {
		t.Fatal("already enabled")
	}
}

func TestClockUpgrade(t *testing.T) {
	a := fakeCLI(t, `case "$*" in
   *"PUT repos/me/custom/contents/"*"sha=`+beforeClockBlob+`"*) echo '{"commit":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}';;
   *"manga-cloud.yml?ref=aa"*) echo '{"sha":"`+beforeClockBlob+`"}';;
   *"manga-cloud.yml?ref=bb"*) echo '{"content":"`+base64.StdEncoding.EncodeToString([]byte(previewTemplate))+`"}';;
   *"/compare/"*) echo '{"status":"ahead","files":[{"filename":".github/workflows/manga-cloud.yml","status":"modified"}]}';;
   *) exit 2 ;;
 esac`)
	rev, err := a.ensureBridge(context.Background(), "repos/me/custom", strings.Repeat("a", 40))
	if err != nil || rev != strings.Repeat("b", 40) {
		t.Fatal(err)
	}
}
