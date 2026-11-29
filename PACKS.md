# Packs: agents shipped as data

A pack is one zip that adds agents to Flotilla. Every file in it is an adapter
definition — JSON, no code — so a pack can offer agents but cannot change how
any of them runs. `flt pack install` copies those files into
`$FLT_HOME/config/adapters`, where the daemon reads them on its next start.

## Layout

A pack is a flat zip. Directories, links and executable entries are refused;
the file names are the adapter ids' file names and nothing else.

```
manifest.json
<one or more adapter files named in the manifest>
```

Nothing else may be in the zip: a file the manifest does not declare is
refused whole, not ignored. A pack that carries undeclared files is either a
mistake or a smuggle, and neither should reach the adapter directory.

## manifest.json

```json
{
  "name": "domestic-wave",
  "version": "1.2.0",
  "description": "One line the list can show.",
  "agents": ["codebuddy.json", "zcode.json"]
}
```

| field        | rules |
| ------------ | ----- |
| `name`       | lower-case letters, digits, `-`, `_`; 1–64 bytes; it becomes the record's file name |
| `version`    | 1–32 bytes, no leading or trailing whitespace |
| `description`| optional, one line |
| `agents`     | 1–64 file names, each ending `.json`, each present in the zip, none repeated |

The manifest is decoded strictly: a field this build does not know refuses the
pack. There is no hook, no postinstall, no script field — an install copies
data and nothing else.

## Adapter files

Each file named in `agents` is one adapter, in the same shape
`$FLT_HOME/config/adapters/<name>.json` uses: `id`, `name`, `command`, `args`,
`mode`, `needs`, `description`, `discovery`, `install`, and the operational
knowledge a PTY session needs (`blocked`, `paste`, `trust_args`, `resume_args`,
`env`). Unknown fields are refused. A file that names no `id` takes the file
name's.

An adapter whose `install` names a package recipe can be installed by
`flt install <id>` afterwards; a pack itself never fetches anything.

## Install, list, remove

```bash
flt pack install [--yes] [--force] <pack.zip>
flt pack list [--json]
flt pack rm [--yes] <name>
```

An install prints what it would write and asks. An adapter file that already
exists is refused unless `--force`: an install must not be the thing that
discovers a user's hand-written adapter by destroying it. A failure part-way
removes the files it did write, so a failed install leaves no half pack.

The receipt of a completed install lives at
`$FLT_HOME/config/packs/<name>.json` — the manifest as installed, the files it
wrote, and when. `flt pack rm <name>` removes exactly those files and the
receipt, nothing else: an adapter the user added after the install survives.
A file that is already gone is noted and the removal carries on.

## Publishing

A pack is one zip; hosting is yours. Name the archive after the manifest's
`name` and `version` (`domestic-wave-1.2.0.zip`) so a receipt and its archive
can be told apart. An agent that needs a login still needs the user to log in
inside the agent's own CLI — a pack does not carry credentials and this build
never stores vendor credentials for an agent.
