# Skill Ledger

**Keep one trusted collection of agent skills and use it across your tools and machines.**

Agent skills often end up copied into separate directories for Codex, Claude Code, OpenCode, and other tools. Once copied, it is hard to remember where each skill came from, tell whether its source changed, or update every copy safely. Moving to another machine means doing it all again.

Skill Ledger gives those skills one portable home: a directory you can put in Git alongside your dotfiles. It imports local or Git-hosted skill packages, records their source and content hash, checks for updates, and links the ledger copies into the skill directories you choose. The ledger works offline after import, so a cloned ledger can be synced on a new machine without contacting the original sources.

![The skle dashboard: skills with their state, source and adoption, and details for the highlighted skill](docs/screenshots/dashboard.png)

## Quick start

1. [Install](#install) `skle`.
2. Create `~/.config/skill-ledger/config.toml` (or `$XDG_CONFIG_HOME/skill-ledger/config.toml`) with absolute paths for your ledger and at least one target:

   ```toml
   ledger_path = "/absolute/path/to/dotfiles/agents/skills"

   [[targets]]
   name = "codex"
   path = "/absolute/path/to/.codex/skills"
   enabled = true
   ```

3. Import a skill package, then inspect and apply its target links:

   ```sh
   skle import /absolute/path/to/my-skill --yes
   skle plan
   skle apply --yes
   ```

A package is a directory containing a regular `SKILL.md`. `import` also accepts a standalone `SKILL.md` or a directory of skill packages. An unconfigured local source is proposed in the import preview and, when you confirm with `--yes`, saved to this machine's config. `plan` shows the links that `apply` will create. It exits with code 3 when changes are pending; that is expected during this workflow.

Run `skle` without a subcommand for the interactive terminal interface. You can import, inspect, update, and choose target tools there too.

## Install

Skill Ledger supports macOS and Linux on amd64 and arm64. The command is called `skle`; run `skle --version` to see which version you have.

### Homebrew

```sh
brew install skarchr/tap/skle
```

Use the full name as shown: Homebrew requires third-party taps to be trusted, and installing by full name trusts only this formula. To upgrade later:

```sh
brew update
brew upgrade skle
```

### Go

With Go 1.26 or newer:

```sh
go install github.com/skarchr/skill-ledger/cmd/skle@latest
```

`@latest` installs the newest tagged release. Replace it with a version such as `@v0.1.0` to pin one, or with `@main` for unreleased changes.

If you install with both Homebrew and Go, `which -a skle` shows which copy runs first.

### Release archive

Download the archive for your platform from a [GitHub release](https://github.com/skarchr/skill-ledger/releases), check it against `checksums.txt`, and put the extracted `skle` binary in a directory on your `PATH`. The macOS binaries are not notarized, so if you downloaded the archive with a browser, clear the quarantine flag before the first run:

```sh
xattr -d com.apple.quarantine skle
```

### From source

To build this checkout:

```sh
go build -o skle ./cmd/skle
```

### Requirements

Git 2.39 or newer is needed at runtime for Git-backed imports. The installed program is a single binary; Git is its only external runtime dependency.

## Configure your machine

The **host config** lives at `$XDG_CONFIG_HOME/skill-ledger/config.toml` (default `~/.config/skill-ledger/config.toml`). It describes where the ledger, local sources, and tool skill directories live on this machine:

```toml
ledger_path = "/absolute/path/to/dotfiles/agents/skills"

[[local_sources]]
id = "personal-skills"
path = "/absolute/path/to/source/skills"

[[targets]]
name = "codex"
path = "/absolute/path/to/.codex/skills"
enabled = true

[[targets]]
name = "claude"
path = "/absolute/path/to/.claude/skills"
enabled = true
```

| Setting | Purpose |
| --- | --- |
| `ledger_path` | Required absolute path to the portable ledger. Imports create it if needed. Commit its skill directories and `skill-ledger.toml` to your own Git repository. |
| `[[local_sources]]` | Optional named roots for local imports. The ledger stores the `id` and package-relative path, while this config stores the machine's absolute path. Source IDs must be unique and source roots cannot overlap. |
| `[[targets]]` | Tool skill directories to sync. Each needs a unique `name`, an absolute `path`, and `enabled = true` to receive links. A missing target directory is created on first use. |

Use `skle --config /path/to/config.toml ...` to select another host config, or `skle --ledger /path/to/ledger ...` to override its ledger path for one command. Paths in the host config are machine-specific and are never written into the portable ledger. Machine-local ownership records, transaction journals, and locks live under `$XDG_STATE_HOME/skill-ledger` (default `~/.local/state/skill-ledger`); Git mirrors use `$XDG_CACHE_HOME/skill-ledger` (default `~/.cache/skill-ledger`).

If you import from a local path outside your configured source roots, Skill Ledger proposes a new source ID and root. Review that binding in the preview. Confirming the import saves it to the host config; cancelling changes neither the config nor the ledger. You can add a named `[[local_sources]]` entry yourself first if you want a stable, memorable ID across machines.

## Use Skill Ledger

### Import and sync

```sh
# Import one local package, a standalone SKILL.md, or a root of packages.
skle import /path/to/my-skill --yes
skle import /path/to/skill-collection --yes

# Import from a remote Git repository. --subpath is relative to its root.
skle import --git https://example.com/org/skills.git \
  --ref main --ref-kind branch --subpath skills --yes

# Review the links for enabled targets, then create them.
skle plan
skle apply --yes
```

The ledger holds the skill packages. Targets receive symlinks to those packages, so you maintain one copy. Skills with the same source folder name can coexist in the ledger: additional copies receive names such as `my-skill-2` and `my-skill-3`. Target symlinks always use the original folder name, so each target can receive only one copy of that name. Use the unique ledger name with commands such as `skle update my-skill-2` or `skle remove my-skill-2`. Reimporting the same source reuses its existing ledger name.

By default, every skill is selected for every enabled target; the TUI lets you choose targets per skill on this machine. If multiple selected skills have the same original name, sync blocks until you deselect the competing copies for that target in the TUI. Imports still succeed. Sync will not replace unrelated files, directories, or links already at a target path.

![Choosing which tools adopt a skill in the terminal interface](docs/screenshots/adoption.png)

### Check and update

```sh
skle status                    # Inspect the ledger without contacting sources.
skle check                     # Compare imports with local and Git sources.
skle update --yes              # Preview and apply available updates.
skle update my-skill --yes     # Update a specific import.
```

`check` reports source changes. If you edited an imported ledger copy, its state becomes `diverged` and a normal update will not overwrite it. To replace it deliberately, review `skle update --overwrite-diverged` and then run `skle update --overwrite-diverged --yes`. The previous copy is saved in machine-local state for undo. It becomes eligible for cleanup after seven days and is deleted on the next ledger inspection (`status`, `check`, `plan`, or a TUI refresh). There is no background cleanup process, so idle machines can retain backups longer. The TUI offers a restore action while an unexpired backup exists.

![Reviewing an update for a Git-sourced skill before applying it](docs/screenshots/update-confirm.png)

`status`, `check`, and `plan` accept `--json` for scripting. Their JSON has `schema_version`, `command`, `result`, and ordered `diagnostics`. Exit codes are 0 for success, 1 for an operational failure, 2 for invalid input or a conflict, and 3 when `check` or `plan` finds pending changes. CLI mutations show a preview and require `--yes`.

### Manage skills and existing links

```sh
skle remove my-skill --yes     # Remove the package, managed links, and its overwrite backup.
skle cache purge --yes         # Delete all Git mirrors and this ledger's overwrite backups.
skle plan --adopt              # Preview adoption of exact existing links.
skle apply --adopt --yes       # Record ownership of those links.
```

Adoption is only for an existing symlink that already points to the matching ledger package. Skill Ledger tracks which links it owns and changes only those links during later syncs. Regular files, directories, and links elsewhere remain untouched.

### Use the terminal interface

Run `skle` to open the dashboard. Its on-screen hints change with the current view. The main actions are:

| Key | Action |
| --- | --- |
| `l` / `e` | Import from a local path / Git source |
| `r` / `R` | Rename the highlighted skill / refresh status and check configured sources |
| `u` / `U` | Update the highlighted skill / all skills |
| `o` / `z` | Overwrite a diverged skill from its source / undo the overwrite |
| `Space` | Choose where the highlighted skill is adopted |
| `c` / `x` | Keep an external skill as your own copy / preview removal |
| `/` | Search; `t`, `s`, and `a` filter by state, source, and adoption |
| `v` | Read the full `SKILL.md` |
| `Tab` / `M` | Mark one skill / mark or unmark all for batch actions |
| `?` / `q` | Show all keys / quit |

Use arrow keys or `j`/`k` to move, `Enter` to focus the details pane, and `Esc` to return to the list. The details pane shows source state, target links, license notices, and configuration health. If a previously managed link is missing, the dashboard offers `Ctrl+R` to repair it. Local path entry has suggestions, and folders containing several skills open a picker before import.

Ledger names entered in the rename popup must be 2–64 characters, start with a letter or number, and contain only letters, numbers, dots, underscores, or hyphens. Renaming preserves package contents and the original target folder name, and updates managed links and adoption selections. Colliding imports offer an editable numeric-suffix suggestion before confirmation.

## Move to another machine

1. Clone the Git repository containing your ledger.
2. Create this machine's host config with the cloned `ledger_path` and its target directories. Bind any available local source IDs to their paths here.
3. Run `skle status`, then `skle plan` to review links.
4. Run `skle apply --yes`.

An unavailable or unbound source is reported as `unbound` during source checks; its imported copy remains usable. Syncing a cloned ledger does not require upstream access. Per-skill target choices and link ownership belong to each machine, so they do not travel with the ledger.

## How it protects your skills

- Imports record source provenance and a hash of package contents. For Git sources, branch refs can move; tags and full commits are pinned to their resolved commit. A new repository commit matters only when the selected package changes.
- Local edits to imported ledger copies are reported as `diverged`. Duplicate names from different sources are stored separately and cannot overwrite each other.
- Package names must be portable, `SKILL.md` must be a regular file, and absolute or package-escaping symlinks are rejected. Full symlink chains are checked; cyclic, missing, and excluded targets are rejected. Git submodules and Git LFS pointer content in a selected package are rejected.
- Import and update carry common license and notice files found above a package into `.skill-ledger-notices/`. If no license file is found, the preview reminds you to check the source's terms.
- Ledger changes are staged and journaled for recovery. Multi-target sync uses rollback if an action fails. Unmanaged target paths block sync rather than being replaced.

## Privacy and retained data

Skill Ledger stores data locally and has no telemetry service. Git imports and source checks contact the configured repository host using your Git authentication. Use Git credential helpers or SSH: URLs containing HTTP userinfo, passwords, query parameters, or fragments are rejected before Git runs.

Import and update previews list the files included in each package. Common credential files (including `.env`, `.aws`, `.ssh`, `.npmrc`, and private-key files or blocks) block imports and updates. Move those files outside the skill package; `.env.example`, `.env.sample`, and `.env.template` remain allowed. These checks are heuristics, not a general secret or personal-data scanner. Review datasets, templates, and every included file before storing a ledger in Git.

Git sources use full repository mirrors under the cache directory. Mirrors include history and content outside the selected package and are retained until explicitly purged. Removing a skill deletes its package, managed links, and overwrite backup, but leaves shared Git mirrors in place. Run `skle cache purge --yes` to delete **all** Git mirrors shared by ledgers on this machine and **all** overwrite backups for the configured ledger. This permanently removes undo history. Ledger packages and target links stay usable offline; the next Git source check or import fetches the repository again. Purge while other Skill Ledger commands are idle; it locks each mirror during deletion but does not prevent another command from refetching afterwards.

Backup expiration is opportunistic, as described above. Use cache purge for immediate local cleanup. Removing or purging data does not erase upstream repositories, the history of a ledger committed to Git, other machines, or filesystem/system backups. If a package contains personal data, account for those copies in your retention and erasure process.

## How it was built

Skill Ledger is developed with the help of AI coding agents, including OpenAI Codex and Claude Code. The maintainer directs the design and decides what is merged, and changes are checked by the project's test suite.

## Contributing

Bug reports and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to build and test your changes.

## License

Skill Ledger is licensed under the [MIT License](LICENSE).

Skill Ledger is provided "as is", without warranty of any kind, and you use it at your own risk. It creates, replaces, and removes files and links in the directories you configure. Review each preview before confirming, and keep your ledger in Git or another backup so you can recover from mistakes or bugs. See the license for the full terms.
