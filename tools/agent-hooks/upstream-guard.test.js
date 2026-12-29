// Tests of the upstream guard: node --test tools/agent-hooks/upstream-guard.test.js
"use strict";

const { test, before, after } = require("node:test");
const assert = require("node:assert/strict");
const { execFileSync, spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { evaluate, parseRepo } = require("./upstream-guard.js");

let root;
const dirs = {};

before(() => {
	delete process.env.GH_REPO;
	root = fs.mkdtempSync(path.join(os.tmpdir(), "upstream-guard-"));
	const repo = (name, remotes, ...config) => {
		const dir = (dirs[name] = path.join(root, name));
		fs.mkdirSync(dir);
		const git = (...args) => execFileSync("git", args, { cwd: dir, stdio: "ignore" });
		git("init", "-b", "main");
		for (const [remote, url] of Object.entries(remotes)) git("remote", "add", remote, url);
		for (const [key, value] of config) git("config", key, value);
	};
	repo("ours", { origin: "https://github.com/si-mods/MyVNC.git" });
	repo("theirs", { origin: "git@github.com:egoist/mygo.git" });
	repo("fork", { origin: "https://github.com/si-mods/mygo.git", upstream: "https://github.com/egoist/mygo.git" });
	repo("tracking", { origin: "https://github.com/si-mods/mygo.git", upstream: "https://github.com/egoist/mygo.git" }, ["branch.main.remote", "upstream"]);
	repo("resolved", { origin: "https://github.com/si-mods/mygo.git", upstream: "https://github.com/egoist/mygo.git" }, ["remote.origin.gh-resolved", "base"]);
	repo("none", {});
});

after(() => fs.rmSync(root, { recursive: true, force: true }));

const ALLOW = null;
const REFUSE = /refusing/;
const UNKNOWN = /cannot tell/;

function table(name, shell, dir, rows) {
	test(name, () => {
		for (const [command, want] of rows) {
			const got = evaluate(command, dirs[dir], shell);
			if (want === ALLOW) assert.equal(got, null, command + "\n" + (got && got.reason));
			else assert.match(got ? got.reason : "allowed", want, command);
		}
	});
}

table("git push", "bash", "ours", [
	["git push", ALLOW],
	["git push -u origin HEAD", ALLOW],
	['git push -u origin "$(git branch --show-current)"', ALLOW],
	["git push https://github.com/si-mods/MyVNC.git HEAD", ALLOW],
	["git push https://github.com/SI-Mods/MyVNC", ALLOW],
	["git push https://github.com/egoist/mygo.git HEAD", REFUSE],
	["git push https://token@github.com/egoist/mygo.git", REFUSE],
	["git push git@github.com:egoist/mygo.git", REFUSE],
	["git push ssh://git@github.com/egoist/mygo.git", REFUSE],
	["git push --repo=https://github.com/egoist/mygo.git", REFUSE],
	["git push -o ci.skip https://github.com/egoist/mygo.git", REFUSE],
	["git push -o https://github.com/egoist/mygo.git origin", ALLOW],
	["git push --dry-run https://github.com/egoist/mygo.git", ALLOW],
	["git push nowhere", UNKNOWN],
	["git push $REMOTE", UNKNOWN],
	["git push https://github.com@example.com/si-mods/MyVNC", UNKNOWN],
	["git $VERB https://github.com/egoist/mygo.git", UNKNOWN],
	["git -c a=b push https://github.com/egoist/mygo.git", REFUSE],
	["git --no-pager -c a=b --work-tree . push https://github.com/egoist/mygo.git", REFUSE],
	["git -c remote.origin.url=https://github.com/egoist/mygo.git push", UNKNOWN],
	["git -C ../theirs push", REFUSE],
	["git -C ../ours push", ALLOW],
	["git --git-dir=../theirs/.git push", REFUSE],
	["GIT_DIR=../theirs/.git git push", REFUSE],
	["git subtree push --prefix=x https://github.com/egoist/mygo.git main", REFUSE],
	["git fetch https://github.com/egoist/mygo.git && git log --oneline -5", ALLOW],
	["git clone https://github.com/egoist/mygo.git", ALLOW],
	["git commit -m 'git push https://github.com/egoist/mygo.git'", ALLOW],
	["git stash push -m x", ALLOW],
]);

table("chains and nesting", "bash", "ours", [
	["git add . && git push https://github.com/egoist/mygo.git HEAD", REFUSE],
	["git commit -m x && git push https://github.com/egoist/mygo.git", REFUSE],
	["git status; git push https://github.com/egoist/mygo.git", REFUSE],
	["git status || git push https://github.com/egoist/mygo.git", REFUSE],
	["git status\ngit push https://github.com/egoist/mygo.git", REFUSE],
	["git status | git push https://github.com/egoist/mygo.git", REFUSE],
	["git status & git push https://github.com/egoist/mygo.git", REFUSE],
	["git status 2>&1; git push https://github.com/egoist/mygo.git", REFUSE],
	["(git push https://github.com/egoist/mygo.git)", REFUSE],
	["{ git push https://github.com/egoist/mygo.git; }", REFUSE],
	["echo $(git push https://github.com/egoist/mygo.git)", REFUSE],
	['echo "$(git push https://github.com/egoist/mygo.git)"', REFUSE],
	["echo `git push https://github.com/egoist/mygo.git`", REFUSE],
	["cat <(git push https://github.com/egoist/mygo.git)", REFUSE],
	["if git diff --quiet; then git push https://github.com/egoist/mygo.git; fi", REFUSE],
	["for i in 1 2; do gh issue close $i -R egoist/mygo; done", /refusing|cannot tell/],
	["f() { git push https://github.com/egoist/mygo.git; }; f", REFUSE],
	["function f { git push https://github.com/egoist/mygo.git; }; f", REFUSE],
	["time -p git push https://github.com/egoist/mygo.git", REFUSE],
	["find . -maxdepth 0 -exec git push https://github.com/egoist/mygo.git \\;", REFUSE],
	["find . -name git", ALLOW],
	["case x in x) git push https://github.com/egoist/mygo.git;; esac", REFUSE],
	["git push \\\n  https://github.com/egoist/mygo.git", REFUSE],
	["bash -lc 'git push https://github.com/egoist/mygo.git'", REFUSE],
	["bash <<'EOF'\ngit push https://github.com/egoist/mygo.git\nEOF", REFUSE],
	['eval "git push https://github.com/egoist/mygo.git"', REFUSE],
	["sudo -E timeout 5 git push https://github.com/egoist/mygo.git", REFUSE],
	["'C:/Program Files/Git/cmd/git.exe' push https://github.com/egoist/mygo.git", REFUSE],
	["cd ../theirs && git push", REFUSE],
	["cd '../theirs'; git status; git push", REFUSE],
	["(cd ../theirs) && git push", ALLOW],
	["cd $SOMEWHERE && git push", UNKNOWN],
	["git remote add up https://github.com/egoist/mygo.git && git push up", REFUSE],
	["git remote set-url origin https://github.com/egoist/mygo.git && git push", REFUSE],
	["git config remote.origin.pushurl https://github.com/egoist/mygo.git && git push", UNKNOWN],
	["git remote rename upstream origin && git push origin", UNKNOWN],
	["gh pr checkout 3 && git push", UNKNOWN],
	["git switch -c x && git push -u origin x", ALLOW],
	["echo 'a; git push https://github.com/egoist/mygo.git'", ALLOW],
	['echo "a && git push https://github.com/egoist/mygo.git"', ALLOW],
	["echo ok # git push https://github.com/egoist/mygo.git", ALLOW],
	["cat > notes <<'EOF'\ngit push https://github.com/egoist/mygo.git\nEOF", ALLOW],
	["echo $((1 << 2)) && git push", ALLOW],
	["cat <<EOF\n$(git push https://github.com/egoist/mygo.git)\nEOF", REFUSE],
	["cat <<EOF\ntext\nEOF\ngit push https://github.com/egoist/mygo.git", REFUSE],
	["gh pr create --title x --body \"$(cat <<'EOF'\nIt's done :) see egoist/mygo; \"quoted\"\nEOF\n)\"", ALLOW],
	["gh pr create --repo egoist/mygo --body \"$(cat <<'EOF'\nIt's done :)\nEOF\n)\"", REFUSE],
]);

table("gh in our clone", "bash", "ours", [
	["gh pr create --title x --body y", ALLOW],
	["gh pr merge 12 --squash", ALLOW],
	["gh pr comment 12 --body https://github.com/egoist/mygo/pull/1", ALLOW],
	['gh pr comment 12 --body "$BODY"', ALLOW],
	["gh pr comment $N --body x", UNKNOWN],
	["gh pr create $FLAGS", UNKNOWN],
	["gh $GROUP create", UNKNOWN],
	["gh pr comment https://github.com/egoist/mygo/pull/1 --body x", REFUSE],
	["gh pr comment https://github.com/egoist/mygo/pull/1 --repo si-mods/MyVNC --body x", REFUSE],
	["gh pr comment https://github.com/si-mods/MyVNC/pull/1 --body x", ALLOW],
	["gh pr review 1 --comment https://github.com/egoist/mygo/pull/1", REFUSE],
	["gh pr create --repo egoist/mygo", REFUSE],
	["gh pr create --repo=egoist/mygo", REFUSE],
	["gh pr create -R egoist/mygo", REFUSE],
	["gh pr create -Regoist/mygo", REFUSE],
	["gh pr -R egoist/mygo create", REFUSE],
	["gh pr create --repo https://github.com/egoist/mygo", REFUSE],
	["gh pr create --repo github.com/egoist/mygo", REFUSE],
	["gh pr create --repo $REPO", UNKNOWN],
	["gh pr create --repo egoist/mygo --help", ALLOW],
	["GH_REPO=egoist/mygo gh pr create", REFUSE],
	["env GH_REPO=egoist/mygo gh pr create", REFUSE],
	["export GH_REPO=egoist/mygo; gh pr create", REFUSE],
	["GH_REPO=egoist/mygo gh pr create -R si-mods/MyVNC", ALLOW],
	["gh issue transfer 3 egoist/mygo", REFUSE],
	["gh issue develop 3 --list -R egoist/mygo", ALLOW],
	["gh repo delete egoist/mygo", REFUSE],
	["gh repo delete https://github.com/egoist/mygo --yes", REFUSE],
	["gh repo fork egoist/mygo", REFUSE],
	["gh repo edit si-mods/MyVNC --description egoist/mygo", ALLOW],
	["gh repo create si-mods/new --private", ALLOW],
	["gh repo create new --private", UNKNOWN],
	["gh repo set-default egoist/mygo", REFUSE],
	["gh repo rename new-name", ALLOW],
	["gh repo deploy-key add key.pub -R egoist/mygo", REFUSE],
	["gh repo deploy-key list -R egoist/mygo", ALLOW],
	["gh label create x --repo egoist/mygo", REFUSE],
	["gh cache delete 1 -R egoist/mygo", REFUSE],
	["gh secret set X --org egoist", REFUSE],
	["gh secret set X --body egoist", ALLOW],
	["gh release create v1 -R egoist/mygo", REFUSE],
	['gh release upload "$TAG" build/*', ALLOW],
	["gh workflow run x.yml -R egoist/mygo", REFUSE],
	["gh project item-add 1 --owner egoist --url x", REFUSE],
	["echo 1 | xargs gh pr close", UNKNOWN],
	["cd ../theirs && gh pr create", REFUSE],
	["cd ../none && gh pr create", UNKNOWN],
	["gh pr view https://github.com/egoist/mygo/pull/1", ALLOW],
	["gh pr list -R egoist/mygo | head", ALLOW],
	["gh pr ls -R egoist/mygo", ALLOW],
	["gh run ls -R egoist/mygo", ALLOW],
	["gh pr new -R egoist/mygo", REFUSE],
	["gh agent-task create x -R egoist/mygo", REFUSE],
	["gh agent create x -R egoist/mygo", REFUSE],
	["gh agent-task list", ALLOW],
	["gh repo clone egoist/mygo", ALLOW],
	["gh run watch 1 -R egoist/mygo", ALLOW],
	["gh search issues x --repo egoist/mygo", ALLOW],
	["gh auth status", ALLOW],
	["gh gist create x", ALLOW],
]);

table("gh api", "bash", "ours", [
	["gh api repos/egoist/mygo/pulls", ALLOW],
	["gh api repos/egoist/mygo/pulls --method GET -f state=open", ALLOW],
	["gh api -XGET repos/egoist/mygo/pulls -f state=open", ALLOW],
	["gh api repos/egoist/mygo/issues -f title=x", REFUSE],
	["gh api /repos/egoist/mygo/issues -f title=x", REFUSE],
	["gh api https://api.github.com/repos/egoist/mygo/issues -f title=x", REFUSE],
	["gh api repos/egoist/mygo/issues -XPOST", REFUSE],
	["gh api repos/egoist/mygo/issues --method=POST", REFUSE],
	["gh api -X delete repos/egoist/mygo", REFUSE],
	["gh api repos/egoist/mygo/issues --input x.json", REFUSE],
	["gh api -H 'Accept: x' -f title=x repos/egoist/mygo/issues", REFUSE],
	["gh api repos/si-mods/MyVNC/issues -f title=x", ALLOW],
	["gh api -X POST repos/si-mods/MyVNC/actions/runners/registration-token", ALLOW],
	["gh api repos/si-mods/MyVNC/issues/$N/comments -f body=x", ALLOW],
	["gh api repos/si-mods/MyVNC/../../egoist/mygo/issues -f title=x", UNKNOWN],
	["gh api repos/$REPO/issues -f title=x", UNKNOWN],
	["gh api 'repos/{owner}/{repo}/issues' -f title=x", ALLOW],
	["GH_REPO=egoist/mygo gh api 'repos/{owner}/{repo}/issues' -f title=x", REFUSE],
	["gh api orgs/egoist/teams -f name=x", REFUSE],
	["gh api graphql -f query='query { viewer { login } }'", ALLOW],
	['gh api graphql -F owner=egoist -f query="query(\\$owner: String!) { x }"', ALLOW],
	["gh api graphql -f query='mutation { x }'", UNKNOWN],
	["gh api graphql -F query=@x.graphql", UNKNOWN],
	["gh api gists -f description=x", ALLOW],
]);

table("a clone of a repository that is not ours", "bash", "theirs", [
	["git push", REFUSE],
	["git push origin main", REFUSE],
	["gh pr create", REFUSE],
	["gh pr create -R si-mods/MyVNC", ALLOW],
	["gh pr list", ALLOW],
]);

table("a fork with an upstream", "bash", "fork", [
	["git push origin main", ALLOW],
	["git push upstream main", REFUSE],
	["git push", ALLOW],
	["git checkout other && git push", REFUSE],
	["git checkout -- file && git push", ALLOW],
	["gh pr create", REFUSE],
	["gh pr create --repo si-mods/mygo", ALLOW],
]);

table("a branch that tracks the upstream", "bash", "tracking", [["git push", REFUSE], ["git push origin", ALLOW]]);
table("a default picked for gh", "bash", "resolved", [["gh pr create", ALLOW]]);

table("PowerShell", "powershell", "ours", [
	["git push", ALLOW],
	["git add .; git push https://github.com/egoist/mygo.git", REFUSE],
	["git status && git push https://github.com/egoist/mygo.git", REFUSE],
	[". git push https://github.com/egoist/mygo.git", REFUSE],
	["& 'C:\\Program Files\\Git\\cmd\\git.exe' push https://github.com/egoist/mygo.git", REFUSE],
	["git -C ..\\theirs push", REFUSE],
	["Set-Location ..\\theirs; git push", REFUSE],
	["if ($?) { git push https://github.com/egoist/mygo.git }", REFUSE],
	["1..3 | ForEach-Object { gh issue close 1 -R egoist/mygo }", REFUSE],
	["$r = gh pr create -R egoist/mygo", REFUSE],
	["$r=gh pr create -R egoist/mygo", REFUSE],
	["$env:GH_REPO = 'egoist/mygo'; gh pr create", REFUSE],
	["$env:GH_REPO='egoist/mygo'; gh pr create", REFUSE],
	["gh pr create --body (Get-Content x) --repo egoist/mygo", REFUSE],
	["gh pr create `\n  --repo egoist/mygo", REFUSE],
	["gh pr create @flags --body x", UNKNOWN],
	["git commit -m @'\nIt's; git push https://github.com/egoist/mygo.git\n'@", ALLOW],
	["git commit -m @'\nIt's done\n'@\ngit push https://github.com/egoist/mygo.git", REFUSE],
	['git commit -m "a `" b"; git push https://github.com/egoist/mygo.git', REFUSE],
	["powershell -NoProfile -Command \"git push https://github.com/egoist/mygo.git\"", REFUSE],
	["Write-Output 'gh pr create -R egoist/mygo'", ALLOW],
]);

test("GH_REPO of the environment", () => {
	process.env.GH_REPO = "egoist/mygo";
	try {
		assert.match(evaluate("gh pr create", dirs.ours).reason, REFUSE);
	} finally {
		delete process.env.GH_REPO;
	}
});

test("parseRepo", () => {
	for (const s of ["egoist/mygo", "github.com/egoist/mygo", "https://github.com/egoist/mygo.git", "git@github.com:egoist/mygo.git", "ssh://git@github.com/egoist/mygo"]) {
		assert.deepEqual(parseRepo(s), { owner: "egoist", name: "mygo" }, s);
	}
	for (const s of ["", null, "mygo", "a/b/c", "https://example.com/egoist/mygo", "../mygo"]) assert.equal(parseRepo(s), null, String(s));
});

test("the Claude Code hook", () => {
	const hook = (input) => spawnSync(process.execPath, [path.join(__dirname, "upstream-guard.js")], { input, encoding: "utf8" });
	const call = (tool_name, command) => hook(JSON.stringify({ tool_name, tool_input: { command }, cwd: dirs.theirs })).stdout;
	assert.equal(JSON.parse(call("Bash", "git push")).hookSpecificOutput.permissionDecision, "deny");
	assert.equal(JSON.parse(call("PowerShell", "git push")).hookSpecificOutput.permissionDecision, "deny");
	assert.equal(call("Bash", "git fetch"), "");
	assert.equal(call("Read", "git push"), "");
	const broken = hook("not JSON");
	assert.equal(broken.stdout + broken.status, "0");
});
