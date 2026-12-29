// Upstream guard: blocks agent writes to GitHub repositories whose owner is not
// on the allowlist. Reads stay allowed, so inspecting an upstream PR or issue
// keeps working; creating, commenting, merging, pushing and releasing do not,
// since those are what "do not touch upstream" means here.
//
// One module serves both hook runtimes:
//   - omp:     .omp/hooks/pre/upstream-guard.ts imports evaluate() and blocks
//              the bash tool call with its reason.
//   - Claude:  .claude/settings.json runs this file as a PreToolUse command,
//              which reads the tool call as JSON on stdin and prints a deny.
//
// The Claude hook needs Node.js on the PATH, which nothing else in this project
// does. Without it the hook does nothing: there is no guard, and no error.
// The tests need Node too: node --test tools/agent-hooks/upstream-guard.test.js
//
// The allowlist is the single knob. Writes to a repository whose owner is not
// listed are refused; so are writes whose repository cannot be determined,
// because that is a guess in the wrong direction. Commands that only touch the
// caller's own account (gists, keys, settings) are not looked at.
//
// It keeps an agent from slipping, not from trying: it reads the command line
// only, so a script, an alias, a program held in a variable or another HTTP
// client goes past it.
"use strict";

const { execFileSync } = require("child_process");
const os = require("os");
const path = require("path");

// GitHub owners whose repositories the agent may write to, in lower case.
const ALLOWED_OWNERS = new Set(["si-mods"]);

const setOf = (words) => new Set(words.split(" "));

// The gh groups that act on a repository or an organization, with the verbs
// that only read or stay on this machine, beside ls, the alias of list. Every
// other verb is a write.
const GH_READ_VERBS = {
	pr: setOf("list status view diff checks checkout"),
	issue: setOf("list status view"),
	release: setOf("list view download verify verify-asset"),
	repo: setOf("list view clone gitignore license"),
	workflow: setOf("list view"),
	run: setOf("list view watch download"),
	secret: setOf("list"),
	variable: setOf("list get"),
	label: setOf("list"),
	cache: setOf("list"),
	project: setOf("list view field-list item-list"),
	"agent-task": setOf("list view"),
};

// The other names of a group.
const GH_GROUP_ALIASES = { "agent-tasks": "agent-task", agent: "agent-task", agents: "agent-task" };

// The repo verbs whose argument names the repository they act on.
const REPO_ARG_VERBS = setOf("create fork edit archive unarchive delete set-default sync");

// The gh flags that take a value, from gh 2.83. A flag missing here has its
// value read as an argument, which can refuse too much but not too little.
const GH_VALUE_FLAGS = setOf(
	"repo assignee base body body-file head label milestone project recover reviewer template title " +
	"author-email match-head-commit subject comment reason add-assignee add-label add-project " +
	"add-reviewer remove-assignee remove-label remove-project remove-reviewer branch-repo name " +
	"discussion-category notes notes-file notes-start-tag target tag description gitignore homepage " +
	"license remote source team fork-name org remote-name add-topic default-branch remove-topic " +
	"visibility branch field raw-field ref job app env env-file repos color cache header hostname " +
	"input jq method preview format owner url",
);

// Where one of those is a switch instead.
const GH_SWITCHES = { "pr review": "comment", "repo fork": "remote", "repo edit": "template" };

// The one-letter flags that take a value, by command; -R does everywhere.
const GH_SHORT_VALUES = {
	"pr create": "abBFHlmprtT", "pr merge": "AbFt", "pr close": "c", "pr reopen": "c", "pr edit": "bBFmt",
	"pr comment": "bF", "pr review": "bF", "pr lock": "r", "pr revert": "bFt",
	"issue create": "abFlmptT", "issue close": "cr", "issue reopen": "c", "issue edit": "bFmt",
	"issue comment": "bF", "issue lock": "r", "issue develop": "bn",
	"release create": "nFt", "release edit": "nFt",
	"repo create": "dghlrstp", "repo edit": "dh", "repo sync": "bs",
	"workflow run": "Ffr", "run rerun": "j", "cache delete": "r",
	"secret set": "abeforv", "secret delete": "aeo", "variable set": "beforv", "variable delete": "eo",
	"label create": "cd", "label edit": "cdn", "agent-task create": "abF", api: "FHqXpft",
};

// parseRepo reads a GitHub repository out of owner/name, a URL or a git remote.
function parseRepo(text) {
	const s = String(text || "").trim();
	const m = /^(?:github\.com\/)?([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)$/i.exec(s);
	return m ? repoOf(m[1], m[2]) : parseRemote(s);
}

// parseRemote reads a GitHub repository out of a URL git or gh accepts.
function parseRemote(text) {
	const m =
		/^(?:https?|git|ssh|git\+ssh):\/\/(?:[^/@\s]*@)?(?:www\.|ssh\.)?github\.com(?::\d+)?\/([\w.-]+)\/([\w.-]+)\/?$/i.exec(text) ||
		/^(?:[\w.-]+@)?github\.com:\/?([\w.-]+)\/([\w.-]+)\/?$/i.exec(text) ||
		/^github\.com\/([\w.-]+)\/([\w.-]+)\/?$/i.exec(text);
	return m && repoOf(m[1], m[2]);
}

function repoOf(owner, name) {
	name = name.replace(/\.git$/, "");
	return /^\.*$/.test(owner) || /^\.*$/.test(name) ? null : { owner, name };
}

// Parser splits a command line into the simple commands a shell would run. A
// list is an array of commands; a command has
//   words: { text, dynamic, bare, quoted }, with the quotes off. dynamic is set
//          when a variable or a substitution is part of the word, which stays
//          in the text as $NAME or $(); bare when that part is not in quotes,
//          so that it may become several words.
//   subs:  the lists of its subshells, substitutions and script blocks
//   docs:  its here-documents and here-strings
// Input it cannot make sense of is read as far as it goes.
class Parser {
	constructor(src, shell) {
		this.src = src.replace(/\r\n?/g, "\n");
		this.ps = shell === "powershell";
		this.shell = shell;
		this.pos = 0;
		this.heredocs = []; // announced on this line, their text comes after it
	}

	at(s) {
		return this.src.startsWith(s, this.pos);
	}

	// list reads commands up to close, or to the end.
	list(close) {
		const out = [];
		let cmd = { words: [], subs: [], docs: [] };
		let word = null;
		let redirect = null; // what the next word is instead of an argument
		const start = () => (word ||= { text: "", dynamic: false, bare: false, quoted: false });
		const endWord = () => {
			if (!word) return;
			if (!redirect) cmd.words.push(word);
			else if (redirect.kind === "string") cmd.docs.push(word.text);
			else if (redirect.kind === "heredoc") this.heredocs.push({ cmd, tabs: redirect.tabs, end: word.text, literal: word.quoted });
			word = redirect = null;
		};
		const endCommand = () => {
			endWord();
			redirect = null;
			if (cmd.words.length || cmd.subs.length) out.push(cmd);
			cmd = { words: [], subs: [], docs: [] };
		};
		// nested reads a list that is part of the current word.
		const nested = (end) => {
			this.pos++;
			const sub = this.list(end);
			cmd.subs.push(sub);
			start().text += "$()";
			word.dynamic = word.bare = true;
			return sub;
		};

		while (this.pos < this.src.length) {
			const c = this.src[this.pos];
			if (c === close) {
				this.pos++;
				endCommand();
				return out;
			}
			if (c === "\n") {
				endCommand();
				this.pos++;
				this.readHeredocs();
			} else if (/\s/.test(c)) {
				endWord();
				this.pos++;
			} else if (c === "#" && !word) {
				this.skipTo("\n");
			} else if (this.ps && this.at("<#")) {
				this.skipTo("#>");
				this.pos += 2;
			} else if (c === "&" && this.src[this.pos + 1] === ">") {
				endWord();
				this.pos += this.at("&>>") ? 3 : 2;
				redirect = { kind: "file" };
			} else if (c === ";" || c === "|" || c === "&") {
				endCommand();
				this.pos++;
			} else if (!this.ps && (this.at("<(") || this.at(">("))) {
				this.pos++;
				nested(")");
			} else if (c === "<" || c === ">") {
				if (word && !word.quoted && /^(?:\d+|\*)$/.test(word.text)) word = null; // 2>
				endWord();
				if (!this.ps && this.at("<<<")) {
					this.pos += 3;
					redirect = { kind: "string" };
				} else if (!this.ps && this.at("<<")) {
					const tabs = this.at("<<-");
					this.pos += tabs ? 3 : 2;
					redirect = { kind: "heredoc", tabs };
				} else {
					this.pos++;
					if (/[>|&]/.test(this.src[this.pos] || "")) this.pos++;
					redirect = { kind: "file" };
				}
			} else if (c === "(" || (this.ps && c === "{")) {
				if (!this.ps && !word && !cmd.words.length && this.at("((")) {
					this.skipArithmetic();
				} else if (!word && !cmd.words.length) {
					this.pos++;
					cmd.subs.push(this.list(c === "(" ? ")" : "}"));
				} else if (!nested(c === "(" ? ")" : "}").length && !this.ps) {
					endCommand(); // f() of a function; its body follows
				}
			} else if (c === ")" || (this.ps && c === "}")) {
				endCommand(); // of a case pattern, or one too many
				this.pos++;
			} else if (this.ps && !word && /^@(["'])[ \t]*\n/.test(this.src.slice(this.pos, this.pos + 80))) {
				this.readHereString(start(), cmd);
			} else if (c === (this.ps ? "`" : "\\")) {
				if (this.src[this.pos + 1] !== "\n") {
					start().text += this.src[this.pos + 1] || "";
					word.quoted = true;
				}
				this.pos += 2;
			} else if (c === "'") {
				start().quoted = true;
				this.readSingle(word);
			} else if (c === '"') {
				start().quoted = true;
				this.pos++;
				this.readDouble(word, cmd, '"');
			} else if (c === "`") {
				this.readBackquotes(start(), cmd);
				word.bare = true;
			} else if (c === "$") {
				const first = !word && !cmd.words.length;
				start();
				if (!this.ps && this.at("$'")) {
					this.pos++;
					word.quoted = true;
					this.readAnsi(word);
				} else if (!this.ps && this.at('$"')) {
					this.pos++;
				} else {
					this.readDollar(word, cmd);
					word.bare = word.dynamic;
				}
				if (this.ps && first && this.src[this.pos] === "=") { // $name=value
					endWord();
					start().text = "=";
					this.pos++;
					endWord();
				}
			} else {
				start().text += c;
				if (this.ps && word.text === "@" && /\w/.test(this.src[this.pos + 1] || "")) word.dynamic = word.bare = true; // @args
				this.pos++;
			}
		}
		endCommand();
		return out;
	}

	skipTo(s) {
		const i = this.src.indexOf(s, this.pos);
		this.pos = i < 0 ? this.src.length : i;
	}

	// skipArithmetic passes over ((...)), which runs nothing.
	skipArithmetic() {
		let depth = 0;
		do {
			if (this.src[this.pos] === "(") depth++;
			if (this.src[this.pos] === ")") depth--;
			this.pos++;
		} while (depth > 0 && this.pos < this.src.length);
	}

	readSingle(word) {
		for (;;) {
			const from = ++this.pos;
			this.skipTo("'");
			word.text += this.src.slice(from, this.pos++);
			if (!this.ps || !this.at("'")) return; // PowerShell writes ' as ''
			word.text += "'";
		}
	}

	// readAnsi reads $'...'.
	readAnsi(word) {
		this.pos++;
		while (this.pos < this.src.length && !this.at("'")) {
			if (this.at("\\")) {
				const e = this.src[++this.pos];
				word.text += { n: "\n", t: "\t", r: "\r" }[e] || e;
			} else {
				word.text += this.src[this.pos];
			}
			this.pos++;
		}
		this.pos++;
	}

	// readDouble reads text with substitutions in it, up to end, or to the end
	// of the input for null, as in a here-document.
	readDouble(word, cmd, end) {
		while (this.pos < this.src.length) {
			const c = this.src[this.pos];
			const next = this.src[this.pos + 1] || "";
			if (c === end) {
				this.pos++;
				if (!this.ps || !this.at(end)) return; // PowerShell writes " as ""
				word.text += end;
				this.pos++;
			} else if (this.ps ? c === "`" : c === "\\" && /[$`"\\\n]/.test(next)) {
				if (next !== "\n") word.text += next;
				this.pos += 2;
			} else if (c === "`") {
				this.readBackquotes(word, cmd);
			} else if (c === "$") {
				this.readDollar(word, cmd);
			} else {
				word.text += c;
				this.pos++;
			}
		}
	}

	readBackquotes(word, cmd) {
		let inner = "";
		this.pos++;
		while (this.pos < this.src.length && !this.at("`")) {
			if (this.at("\\") && /[$`\\]/.test(this.src[this.pos + 1] || "")) this.pos++;
			inner += this.src[this.pos++] || "";
		}
		this.pos++;
		cmd.subs.push(parse(inner, this.shell));
		word.text += "$()";
		word.dynamic = true;
	}

	// readDollar reads a variable, a substitution or a lone $.
	readDollar(word, cmd) {
		if (!this.ps && this.at("$((")) {
			this.pos++;
			this.skipArithmetic();
			word.text += "$()";
		} else if (this.at("$(")) {
			this.pos += 2;
			cmd.subs.push(this.list(")"));
			word.text += "$()";
		} else {
			const rest = this.src.slice(this.pos);
			const m = /^\$\{[^}]*\}/.exec(rest) || (this.ps ? /^\$(?:\w+(?::\w+)?|[?^$])/ : /^\$(?:[A-Za-z_]\w*|[\d@*#?!$-])/).exec(rest);
			word.text += m ? m[0] : "$";
			this.pos += m ? m[0].length : 1;
			if (!m) return;
		}
		word.dynamic = true;
	}

	// readHereString reads PowerShell's @"..."@ and @'...'@.
	readHereString(word, cmd) {
		const quote = this.src[this.pos + 1];
		this.skipTo("\n");
		const from = this.pos + 1;
		this.skipTo("\n" + quote + "@");
		const text = this.src.slice(from, this.pos);
		this.pos += 3;
		word.quoted = true;
		if (quote === "'") word.text += text;
		else new Parser(text, this.shell).readDouble(word, cmd, null);
	}

	readHeredocs() {
		for (const doc of this.heredocs.splice(0)) {
			let text = "";
			while (this.pos < this.src.length) {
				const from = this.pos;
				this.skipTo("\n");
				let line = this.src.slice(from, this.pos++);
				if (doc.tabs) line = line.replace(/^\t+/, "");
				if (line === doc.end) break;
				text += line + "\n";
			}
			doc.cmd.docs.push(text);
			if (!doc.literal) new Parser(text, this.shell).readDouble({ text: "" }, doc.cmd, null);
		}
	}
}

function parse(command, shell) {
	return new Parser(command, shell).list(null);
}

// git runs a git query in dir and returns the lines it prints, none if it
// fails or dir is not known.
function git(dir, args) {
	if (!dir) return [];
	try {
		const out = execFileSync("git", args, { cwd: dir, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"], timeout: 5000 });
		return out.split("\n").map((l) => l.trim()).filter(Boolean);
	} catch {
		return [];
	}
}

// State is what the commands before one have changed for it.
class State {
	constructor(dir, ghRepo) {
		this.dir = dir; // null: not known
		this.ghRepo = ghRepo; // GH_REPO
		this.remotes = new Map(); // URLs given to remotes, by directory and name
		this.remotesChanged = false; // in a way that is not followed
		this.branch = ""; // "switched" to another, or "pr" for one gh checked out
	}

	copy() {
		const s = Object.assign(new State(), this);
		s.remotes = new Map(this.remotes);
		return s;
	}
}

// chdir is the directory cd to takes from dir to, null when it cannot be told.
function chdir(dir, to) {
	if (/[$*?]/.test(to) || to === "-") return null;
	let t = to.replace(/^~(?=$|[\\/])/, () => os.homedir());
	if (t.startsWith("~")) return null;
	if (process.platform === "win32") t = t.replace(/^\/([a-z])(?=\/|$)/i, "$1:/"); // Git Bash's /c/dir
	if (!dir && !path.isAbsolute(t)) return null;
	return path.resolve(dir || "", t);
}

// remoteRepos are the repositories a push to the remote, a name or a URL,
// writes to; null stands for one that cannot be told.
function remoteRepos(state, dir, options, remote) {
	if (state.remotesChanged) return [null];
	const given = state.remotes.get(dir + "\n" + remote);
	if (given !== undefined) return [parseRemote(given)];
	if (/[:\\$]|^[./~]/.test(remote)) return [parseRemote(remote)];
	const urls = git(dir, [...options, "remote", "get-url", "--push", "--all", remote]);
	return urls.length ? urls.map(parseRemote) : [null];
}

// defaultRemotes are the remotes a push that names none may go to.
function defaultRemotes(state, dir, options) {
	const config = (...args) => git(dir, [...options, "config", ...args]);
	const names = git(dir, [...options, "remote"]);
	if (state.branch === "pr") return [];
	if (state.branch === "switched") {
		const set = config("--get-regexp", "^(branch\\..*\\.(pushremote|remote)|remote\\.pushdefault)$");
		return [...new Set([...names, ...set.map((l) => l.slice(l.lastIndexOf(" ") + 1))])];
	}
	const branch = git(dir, [...options, "symbolic-ref", "--short", "HEAD"])[0];
	const set =
		(branch && config("--get", "branch." + branch + ".pushRemote")[0]) ||
		config("--get", "remote.pushDefault")[0] ||
		(branch && config("--get", "branch." + branch + ".remote")[0]);
	return [set || (names.length === 1 ? names[0] : "origin")];
}

// gitWrite returns the repositories a git command writes to as
// { what, repos }, or null when it writes to none.
function gitWrite(args, state, env) {
	let dir = state.dir;
	let changed = state.remotesChanged || Object.keys(env).some((k) => k.startsWith("GIT_CONFIG"));
	const options = env.GIT_DIR ? ["--git-dir", env.GIT_DIR] : [];
	let i = 0;
	for (; i < args.length && args[i].text.startsWith("-"); i++) {
		const [name, ...value] = args[i].text.split("=");
		if (!/^(?:-[Cc]|--(?:git-dir|work-tree|namespace|config-env|super-prefix|attr-source))$/.test(name)) continue;
		const v = name.startsWith("--") && value.length ? value.join("=") : (args[++i] || { text: "" }).text;
		if (name === "-C") dir = chdir(dir, v);
		if (name === "--git-dir") options.push(name, v);
		if (/^(?:-c|--config-env)$/.test(name) && /^(?:remote|url|branch|push|alias)\./i.test(v)) changed = true;
	}
	if (!args[i]) return null;
	if (args[i].dynamic) return { what: "git " + args[i].text, repos: [null] };
	let verb = args[i].text;
	let rest = args.slice(i + 1);
	if (verb === "subtree" || verb === "lfs") {
		const at = rest.findIndex((w) => w.text === "push");
		if (at < 0) return null;
		verb = "push";
		rest = rest.filter((_, n) => n !== at);
	}

	const plain = rest.filter((w) => !w.text.startsWith("-"));
	if (verb === "remote" && plain[0]) {
		const [name, url] = plain[0].text === "add" ? plain.slice(-2) : plain[0].text === "set-url" ? plain.slice(1) : [];
		if (name && url) state.remotes.set(dir + "\n" + name.text, url.text);
		if (plain[0].text === "rename") state.remotesChanged = true;
	} else if (verb === "config") {
		const at = rest.findIndex((w) => /^(?:remote|url|branch|push|alias)\./i.test(w.text));
		if (at >= 0 && (rest[at + 1] || rest.some((w) => /^(?:--unset|unset$|--add)/.test(w.text)))) state.remotesChanged = true;
	} else if ((verb === "checkout" || verb === "switch") && plain.length && !rest.some((w) => w.text === "--")) { // -- file stays on the branch
		state.branch = "switched";
	}
	if (verb !== "push") return null;

	let remote = null;
	let named = null; // by --repo, which an argument overrides
	for (let n = 0; n < rest.length; n++) {
		const t = rest[n].text;
		if (/^(?:-n|--dry-run|-h|--help)$/.test(t)) return null;
		if (/^(?:-o|-P|--push-option|--receive-pack|--exec|--prefix)$/.test(t)) n++;
		else if (t === "--repo") named = rest[++n];
		else if (t.startsWith("--repo=")) named = { text: t.slice(7) };
		else if (!t.startsWith("-") && !remote) remote = rest[n];
	}
	remote ||= named;
	const from = changed ? Object.assign(state.copy(), { remotesChanged: true }) : state;
	const names = remote ? [remote.text] : defaultRemotes(state, dir, options);
	return { what: "git push", repos: names.flatMap((name) => remoteRepos(from, dir, options, name)) };
}

// baseRepos are the repositories gh may act on when the command names none:
// GH_REPO, or the default picked with gh repo set-default, or any remote.
function baseRepos(state, ghRepo) {
	if (ghRepo) return [parseRepo(ghRepo)];
	const dir = state.dir;
	const given = [...state.remotes].filter(([k]) => k.startsWith(dir + "\n"));
	const names = git(dir, ["remote"]).filter((n) => !state.remotes.has(dir + "\n" + n));
	if (state.remotesChanged) return [null];
	const url = (name) => state.remotes.get(dir + "\n" + name) || git(dir, ["remote", "get-url", name])[0];
	const resolved = git(dir, ["config", "--get-regexp", "^remote\\..*\\.gh-resolved$"]);
	if (resolved.length) {
		return resolved.map((l) => {
			const [, name, value] = /^remote\.(.*)\.gh-resolved (.*)$/.exec(l) || [];
			return value === "base" ? parseRemote(url(name) || "") : parseRepo(value);
		});
	}
	return [...given.map(([, u]) => u), ...names.map(url)].map((u) => parseRemote(u || "")).filter(Boolean);
}

// ghArgs separates the arguments of a gh command from its flags, whose values
// it returns by name.
function ghArgs(words, command) {
	const shorts = "R" + (GH_SHORT_VALUES[command] || "");
	const args = [];
	const flags = {};
	const add = (name, value) => (flags[name] ||= []).push(value || { text: "" });
	for (let i = 0; i < words.length; i++) {
		const w = words[i];
		const long = /^--([\w-]+)(?:=([\s\S]*))?$/.exec(w.text);
		if (w.text === "--") {
			args.push(...words.slice(i + 1));
			break;
		} else if (long) {
			const takes = GH_VALUE_FLAGS.has(long[1]) && GH_SWITCHES[command] !== long[1];
			add(long[1], long[2] !== undefined ? { ...w, text: long[2] } : takes ? words[++i] : null);
		} else if (/^-[A-Za-z]/.test(w.text)) {
			for (let j = 1; j < w.text.length; j++) {
				const takes = shorts.includes(w.text[j]);
				const value = w.text.slice(j + 1).replace(/^=/, "");
				add(w.text[j], !takes ? null : value ? { ...w, text: value } : words[++i]);
				if (takes) break;
			}
		} else {
			args.push(w);
		}
	}
	const help = flags.help || (flags.h && !shorts.includes("h"));
	return { args, help, get: (...names) => names.flatMap((n) => flags[n] || []) };
}

// ghWrite is gitWrite for a gh command.
function ghWrite(words, state, ghRepo) {
	// The group and the verb are the first words that are not flags.
	const head = [];
	const rest = [];
	for (let i = 0; i < words.length; i++) {
		const t = words[i].text;
		if (t === "-R" || t === "--repo") rest.push(words[i], words[++i] || { text: "" });
		else if (t.startsWith("-") || head.length === 2 || (head[0] && head[0].text === "api")) rest.push(words[i]);
		else head.push(words[i]);
	}
	const verb = head[1] && head[1].text;
	const name = head[0] ? head[0].text : "";
	const group = Object.hasOwn(GH_GROUP_ALIASES, name) ? GH_GROUP_ALIASES[name] : name;
	if (head.some((w) => w.dynamic)) return { what: "gh " + head.map((w) => w.text).join(" "), repos: [null] };
	if (group === "api") return ghApiWrite(ghArgs(rest, "api"), state, ghRepo);
	if (group === "co" || (group === "pr" && verb === "checkout")) state.branch = "pr";

	const reads = Object.hasOwn(GH_READ_VERBS, group) ? GH_READ_VERBS[group] : null;
	if (!reads || !verb || verb === "ls" || reads.has(verb)) return null;
	const command = group + " " + verb;
	const { args, help, get } = ghArgs(rest, command);
	const write = (repos) => ({ what: "gh " + command, repos });
	if (help) return null;
	if (command === "issue develop" && get("list", "l").length) return null;
	if (command === "repo set-default" && get("view", "v").length) return null;
	if (/^repo (?:autolink|deploy-key)$/.test(command) && (!args[0] || /^(?:list|view)$/.test(args[0].text))) return null;
	if (group === "secret" && get("user", "u").length) return null; // the caller's own

	if (group === "secret" || group === "variable" || group === "project") {
		const owners = group === "project" ? get("owner") : get("org", "o");
		if (owners.length) return owners.at(-1).text === "@me" ? null : write([ownerOnly(owners.at(-1).text)]);
		if (group === "project") return write([null]);
	}

	const named = get("repo", "R").map((w) => parseRepo(w.text));
	const base = () => (named.length ? named : baseRepos(state, ghRepo));
	if (group === "repo" && REPO_ARG_VERBS.has(verb)) {
		if (args[0]) return write([parseRepo(args[0].text)]);
		return write(verb === "create" ? [null] : base());
	}
	const repos = get("branch-repo").map((w) => parseRepo(w.text));
	if (command === "issue transfer" && args.length > 1) repos.push(parseRepo(args.pop().text));
	if ((group === "pr" || group === "issue") && verb !== "create") {
		// A pull request or an issue given by URL is written to where it is,
		// whatever --repo says.
		const urls = args.filter((w) => w.dynamic || /^https?:/i.test(w.text));
		repos.push(...urls.map((w) => (w.dynamic ? null : parseItemURL(w.text))));
		if (urls.length && urls.length === args.length) return write(repos);
	} else if (args.some((w) => w.bare)) {
		repos.push(null); // it may be flags
	}
	const from = base();
	return write([...repos, ...(from.length ? from : [null])]);
}

function ownerOnly(owner) {
	return /^[\w.-]+$/.test(owner) ? { owner, name: "" } : null;
}

// parseItemURL reads the repository out of the URL of a pull request or issue.
function parseItemURL(url) {
	const m = /^(https?:\/\/[^/]+\/[^/]+\/[^/?#]+)/i.exec(url);
	return m && parseRemote(m[1]);
}

// ghApiWrite is ghWrite for gh api: a request with fields is a POST unless a
// method is given.
function ghApiWrite({ args, help, get }, state, ghRepo) {
	const fields = get("raw-field", "f", "field", "F");
	const input = get("input");
	const method = get("method", "X").at(-1);
	if (help || !args[0]) return null;
	if (method ? /^(?:GET|HEAD)$/i.test(method.text) : !fields.length && !input.length) return null;
	const write = (repos) => ({ what: "gh api", repos });
	if (get("hostname").some((w) => w.text.toLowerCase() !== "github.com")) return write([null]);

	const url = args[0].text.replace(/^https:\/\/api\.github\.com(?=\/)/i, "").replace(/^\//, "").replace(/[?#].*$/, "");
	const [root, owner, name] = url.split("/");
	if (url.split("/").includes("..")) return write([null]);
	if (root === "graphql") {
		const query = fields.map((w) => /^query=\s*([\s\S]*)$/.exec(w.text)).filter(Boolean).at(-1);
		const reads = query && !input.length && /^(?:query\b|fragment\b|\{)/.test(query[1]) && !/\bmutation\b/.test(query[1]);
		return reads ? null : { what: "gh api graphql", repos: [null] };
	}
	if (root === "repos" && owner === "{owner}" && name === "{repo}") return write(baseRepos(state, ghRepo));
	if (root === "repos") return write([owner && name ? parseRepo(owner + "/" + name) : null]);
	if (root === "orgs") return write([ownerOnly(owner || "")]);
	if (/^(?:user|gists|notifications|markdown)$/.test(root)) return null; // the caller's own
	return write([null]);
}

// The programs that run the command in their arguments.
const WRAPPERS = setOf("sudo doas env command builtin exec nohup nice timeout stdbuf winpty xargs find");
const SHELLS = setOf("bash sh zsh dash ksh");
const RUNNERS = setOf("gh git pwsh powershell cmd eval iex invoke-expression");
const RESERVED = setOf("if then elif else while until do ! { } time -p return .");

const programOf = (word) => word.text.split(/[\\/]/).pop().toLowerCase().replace(/\.exe$/, "");

// commandWrite returns what one command writes to, as gitWrite does, and
// notes in state what it changes for the ones after it.
function commandWrite(cmd, state, shell) {
	let words = cmd.words;
	const env = {};
	const assign = (word) => {
		const m = /^([A-Za-z_]\w*)=([\s\S]*)$/.exec(word.text);
		if (m) env[m[1]] = m[2];
		return Boolean(m);
	};
	for (;;) {
		const w = words[0];
		if (!w) break;
		if (!w.quoted && RESERVED.has(w.text)) {
			words = words.slice(1);
		} else if (shell !== "powershell" && !w.quoted && w.text === "function") {
			words = words.slice(2); // and the name; the body follows
		} else if (shell === "powershell" && w.text.startsWith("$") && words[1] && words[1].text === "=") {
			if (/^\$env:GH_REPO$/i.test(w.text)) state.ghRepo = words[2] ? words[2].text : "";
			words = words.slice(2);
		} else if (shell !== "powershell" && assign(w)) {
			words = words.slice(1);
		} else if (WRAPPERS.has(programOf(w))) {
			const at = words.findIndex((x, i) => i > 0 && (SHELLS.has(programOf(x)) || RUNNERS.has(programOf(x)) || WRAPPERS.has(programOf(x))));
			if (at < 0) return null;
			words.slice(1, at).forEach(assign);
			words = words.slice(at);
			if (programOf(w) === "xargs") words.push({ text: "$()", dynamic: true, bare: true });
		} else {
			break;
		}
	}
	if (!words.length) {
		if (env.GH_REPO !== undefined) state.ghRepo = env.GH_REPO;
		return null;
	}

	const program = programOf(words[0]);
	const args = words.slice(1);
	const run = (code, sh) => listWrite(parse(code, sh), state.copy(), sh);
	const joined = (list) => list.map((w) => w.text).join(" ");
	if (program === "gh") return ghWrite(args, state, env.GH_REPO ?? state.ghRepo);
	if (program === "git") return gitWrite(args, state, env);
	if (/^(?:cd|chdir|pushd|set-location|sl|push-location)$/.test(program)) {
		const to = args.find((w) => w.text === "-" || !w.text.startsWith("-"));
		state.dir = chdir(state.dir, to ? to.text : "~");
	} else if (/^(?:popd|pop-location)$/.test(program)) {
		state.dir = null;
	} else if (/^(?:export|declare|typeset|unset)$/.test(program)) {
		args.forEach(assign);
		if (env.GH_REPO !== undefined) state.ghRepo = env.GH_REPO;
		if (program === "unset" && args.some((w) => w.text === "GH_REPO")) state.ghRepo = "";
	} else if (SHELLS.has(program)) {
		const at = args.findIndex((w) => /^-[a-z]*c$/.test(w.text));
		if (at >= 0) return args[at + 1] ? run(args[at + 1].text, "bash") : null;
		if (args.every((w) => w.text.startsWith("-"))) return run(cmd.docs.join("\n"), "bash");
	} else if (program === "pwsh" || program === "powershell") {
		const at = args.findIndex((w) => /^-c(?:ommand)?$/i.test(w.text));
		if (at >= 0 || (args[0] && !args[0].text.startsWith("-"))) return run(joined(args.slice(at + 1)), "powershell");
	} else if (program === "cmd") {
		const at = args.findIndex((w) => /^\/{1,2}[ck]$/i.test(w.text));
		if (at >= 0) return run(joined(args.slice(at + 1)), "powershell"); // \ is a plain character in both
	} else if (program === "eval" || program === "iex" || program === "invoke-expression") {
		return run(joined(args), shell);
	}
	return null;
}

// refused reports whether a write goes somewhere it must not.
function refused(write) {
	return !write.repos.length || write.repos.some((r) => !r || !ALLOWED_OWNERS.has(r.owner.toLowerCase()));
}

// listWrite returns the first refused write of a list of commands.
function listWrite(list, state, shell) {
	for (const cmd of list) {
		for (const sub of cmd.subs) {
			const write = listWrite(sub, state.copy(), shell);
			if (write) return write;
		}
		const write = commandWrite(cmd, state, shell);
		if (write && refused(write)) return write;
	}
	return null;
}

// evaluate decides one command line of shell, "bash" or "powershell", run in
// cwd. It returns null when the command may run, and { block, reason } when it
// may not.
function evaluate(command, cwd, shell = "bash") {
	const text = String(command || "");
	if (!/\b(?:gh|git)\b/i.test(text)) return null;
	const write = listWrite(parse(text, shell), new State(cwd || process.cwd(), process.env.GH_REPO || ""), shell);
	if (!write) return null;
	const allowed = [...ALLOWED_OWNERS].join(", ");
	const bad = write.repos.find((r) => r && !ALLOWED_OWNERS.has(r.owner.toLowerCase()));
	if (bad) {
		const where = bad.name ? bad.owner + "/" + bad.name : bad.owner;
		return { block: true, reason: "Upstream guard: refusing \"" + write.what + "\" on " + where + ". Only repositories of " + allowed + " are writable; ask the user before touching another one." };
	}
	if (write.what === "gh api graphql") {
		return { block: true, reason: "Upstream guard: a GraphQL mutation names its target by ID, so the guard cannot tell which repository it writes to. Use a REST path or another gh command, or ask the user." };
	}
	const hint = write.what === "git push" ? "Name a remote or a URL" : write.what === "gh api" ? "Write owner and name out in the path" : "Write the repository out, as with --repo owner/name";
	return { block: true, reason: "Upstream guard: cannot tell which repository \"" + write.what + "\" writes to. " + hint + ", without variables; only repositories of " + allowed + " are writable." };
}

// main is the Claude Code PreToolUse contract: JSON on stdin, a decision on
// stdout. Any failure stays silent, which lets the call through rather than
// blocking work on a broken hook.
function main() {
	let raw = "";
	process.stdin.on("data", (d) => (raw += d)).on("end", () => {
		let verdict;
		try {
			const input = JSON.parse(raw);
			const name = String(input.tool_name || input.toolName || "").toLowerCase();
			if (name !== "bash" && name !== "powershell") return;
			const params = input.tool_input || input.input || {};
			verdict = evaluate(params.command, params.cwd || input.cwd, name);
		} catch {
			return;
		}
		if (!verdict) return;
		process.stdout.write(JSON.stringify({
			hookSpecificOutput: {
				hookEventName: "PreToolUse",
				permissionDecision: "deny",
				permissionDecisionReason: verdict.reason,
			},
		}));
	});
}

module.exports = { evaluate, parseRepo };

if (require.main === module) main();
