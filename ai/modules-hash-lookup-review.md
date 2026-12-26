# Review: hash lookup and the in-file locator

Review of `ai/modules.typ` (as of 384fd66) against `design/modules.md` and `design/modules.mc`.
Scope: everything that turns a hash into bytes.
`ai/modules.typ` is unchanged; this file only proposes.

## Verdict

Your objection is right, and it is stronger than "an update is forced".
The locator has to come out of every hashed file.
Three reasons carry the argument:

1. **The design already needs an out-of-band lookup.**
   A sealed file you did not write cannot be edited.
   When a locator inside it dies, the only fix is a mechanism outside the file.
   Once that mechanism exists, the in-file locator is redundant in the good case and wrong in the bad case.
2. **Under a byte hash, the locator is part of identity.**
   "Never let it affect meaning" (line 470) does not hold.
   Two copies of a library that differ only in a locator string have different hashes, so they are different modules, and their enums are different types (line 686).
3. **The formal model already agrees with you.**
   The Rocq sketch has `Sealed h | Local p` (line 1071).
   A sealed import there is a hash and nothing else.
   Removing the locator makes the syntax match the model.

The replacement is small.
A sealed import is `import <alias> 'sha256:…'`, optionally followed by an ordinary comment.
Bytes are found by asking *stores* for a hash.
Which stores to ask is configuration, command-line arguments, or a directory beside the script, never text inside a hashed file.

The change has two real costs, both in the section "What it costs".
It also removes more rules than it adds.

## Where the document uses the locator today

Every place a rule or a tool reads the locator and behaves differently because of it:

| Line | Consumer | Used for |
|---|---|---|
| 732, 994 | run-time lookup, step 2 | a relative locator is opened and verified when the store misses |
| 717 | fetch | a relative locator in a fetched file resolves against "the location it was fetched from" |
| 718–719 | `msh fetch` | `https:` and `gh:` locators are where the bytes are downloaded from, recursively through the tree |
| 1018 | `msh rehash` | the relative locator names the file on disk whose hash is recomputed |
| 832–835 | `msh update` | the `gh:` locator's repo and path say where the next version is |
| 1020 | `msh deps` | printed |
| 1212 | error messages | the locator's file name is the printable name of a sealed file |

So the locator does three unrelated jobs:

- *fetch location*: where these exact bytes can be downloaded;
- *working-copy link*: which file on my disk this line was hashed from;
- *lineage*: what project this is, so a newer version can be found.

They need different answers, and only the first one is what you objected to.
The findings below take them one at a time.

## Findings

Most serious first.
"Locator-caused" means the problem would not exist if sealed files carried no locator.
An independent read of the document (a separate agent, given the document and not my conclusions) reached findings 1 to 7 as well; the points it added are marked.

### 1. A dead locator in a sealed file cannot be repaired (locator-caused)

`A → B → D`.
B is someone else's library, and its line for D says `'gh:olduser/d@…/d.msh'`.
The repo is renamed or deleted.

- B cannot be edited: its hash is pinned by A.
- B's author can publish B′ with a new locator. B′ has a new hash, so A must change, and so must every other importer of B, transitively. Nothing about the program changed.
- Until then, `msh fetch a.msh` on a clean machine fails at D.

The cascade in line 466 is defensible when *code* changes.
Here it is paid for a string that the document says has no meaning.
The practical answer in every case is "get D's bytes into the store some other way", which is the out-of-band mechanism.
Today that mechanism is an accident: `msh lookup <new-url>` stores what it fetches (line 1015), and the store then answers by hash.

### 2. The locator fragments identity (locator-caused)

A mirror that fixes locators, a fork that moves hosts, or an author who reorganises directories each produce a byte-different file with the same code.

- The store holds both; de-duplication (a stated purpose of hashing) is lost.
- Enum identity is `(file, name)`. `Shape` from the two copies do not mix, and the user gets the "two versions of geo.msh" error (lines 690–696) for two files with identical code.
- A check cache keyed by hash misses.

Comments and whitespace fragment identity in the same way, and that is the accepted price of a byte hash.
The difference is that nobody is ever *required* to edit a comment.

### 3. Relative locators in sealed files have no defined base (locator-caused)

`geo.msh` contains `import s 'sha256:…' './shapes.msh'` (lines 925–926).
Line 717 says the path is relative to "the location it was fetched from".

- The store is `store/sha256/<hex>.msh` (line 721). It does not record where a file came from.
- Read literally, step 2 of the lookup (line 732) applies to a sealed file loaded from the store, because it "was read from disk". The path would then resolve inside the store directory.
- The same hash can be fetched from two places. "Where it was fetched from" is a property of one fetch, not of the file, so it cannot be a rule about the file.
- The facade's hash now depends on the repository's directory layout. Moving `shapes.msh` to `src/` changes `geo.msh`'s hash with no code change.

- Vendoring depends on store state (added by the independent read). If `geo.msh` is in the store *and* at `./vendor/geo.msh`, the parent is loaded from the store, so `./vendor/shapes.msh` is never consulted. The load fails with "run `msh fetch`", which cannot help.
- `..` is not clamped, so a relative locator can leave the repository it was fetched from, or name any file on disk.

To make line 717 work, the store would have to keep a mutable `hash → origin` record beside the bytes.
That record is exactly the external index you are asking for.

### 4. Store-first lookup silently ignores an edited neighbour (exists today, made confusing by the locator)

Lookup is store first, then the relative path (lines 729–733).
`msh add` stores what it hashes (line 1016).

1. `msh add geo ./vendor/geo.msh app.msh`. The bytes are now in the store and the line reads `import geo 'sha256:OLD' './vendor/geo.msh'`.
2. Edit `vendor/geo.msh`.
3. `msh app.msh` runs the *old* code from the store, with no message.
4. On a machine with an empty store, the same directory fails with the mismatch error at lines 754–761.

This is consistent with the theorems, since the hash is the identity.
But the line names a file that is visibly not the file that runs, and the two machines behave differently.
The mismatch error text even says so: it is reached only when "the pinned version is not in the store".
"Nothing can be stale" (line 666) is true only for imports without a hash.

Two more consequences, both from the independent read:

- `rehash` cannot tell "my file" from a vendored third-party file. Both are a sealed import with a relative locator. The mismatch error recommends `msh rehash` (line 759), which would accept a tampered `./vendor/geo.msh`.
- `freeze` rewrites in place and has no inverse. After the first freeze, the working copy needs a rehash on every edit from then on.

### 5. A committed tree can pin bytes that exist nowhere (locator-caused, via in-place `rehash`)

The published form of a multi-file library keeps both a hash and a relative path on each internal import, and the author must run `msh rehash` after every edit (line 1018).
If the author edits `shapes.msh` and commits without rehashing:

- `geo.msh` at that commit pins `H(old shapes)`;
- the repository at that commit holds the new `shapes.msh`;
- every consumer fetching through the `gh:` locator gets a fatal mismatch, and the old bytes exist only in the author's store.

The author's own machine keeps working (finding 4), so nothing tells them.
The cause is that one line carries two facts that can drift apart.

### 6. Recursive fetch contacts hosts chosen by third parties (locator-caused)

`msh fetch app.msh` walks the tree and downloads from whatever URL each sealed file names.
The hash protects the *content*.
It does not protect the *request*:

- a transitive author learns who fetches their dependency and when;
- the URL can point at an internal host, and the request is made from inside your network;
- redirect re-validation and size caps (line 718) reduce this but do not remove it;
- a dead domain can be registered by someone else. The hash stops forged content, not the request. Maven hit exactly this with repositories named in released POMs (see Prior art).

With locations outside the files, the hosts contacted are the ones the user configured or typed.

### 7. Private locations leak into immutable bytes (locator-caused)

An internal host name, a private repository path, or a home-directory layout written into a locator is published with the file and cannot be removed without changing the hash.
The same goes for a URL that carries a credential (a presigned link, a `?token=` raw URL).

### 8. Rules that exist only because the locator is in the file

- `gh:` locators must carry a full 40-hex commit, never a tag or branch (line 719, decision 8).
- HTTPS only, redirects re-validated.
- "The locator must keep enough to re-resolve" (line 835).

As a command-line *argument* to `msh add`, a source can be a tag, a branch, or a moving URL.
It is resolved once, the hash is written, and the source is not consulted again.

## Prior art

Two research passes read primary sources for this.
"Verified" means the cited page or source file was read in that pass.
Anything else is marked.

**Systems that keep the location out of identity.**

| System | Identity | Where the location lives | Note |
|---|---|---|---|
| Dhall | sha256 of the normal form, after imports are substituted | in the expression, but *outside* the hash | Verified from `standard/imports.md`. A dependency's URL can change without changing the importer's hash. `missing sha256:…` is a valid import that resolves from the cache alone. |
| Nix | a fixed-output path is derived from name and hash only | the `url` is in the derivation, not in the output path | Verified. Dependents are not rebuilt "whenever any fetching detail changes, including mirror lists". |
| BitTorrent | SHA-1 of the `info` dictionary | `announce`, `announce-list`, `url-list` are outside `info` | Verified in BEP 3, 12, 19. A magnet link needs only the hash; `dn` is a display name. No BEP states the rationale. |
| Git submodules | the tree entry is a commit hash | `.gitmodules`, copied to `.git/config`, rewritable with `url.<base>.insteadOf` | Verified. |
| Git LFS | pointer file is `oid sha256:…` and `size` | remote or `.lfsconfig` | Pointer format verified; the endpoint rule is from memory. |
| Unison, Scrapscript | hash | codebase / "scrapyard" | Verified: no locator in code. |
| Yarn Berry, pnpm | name, version, checksum | registry configuration | Verified from their own lockfiles. |

The point about Dhall matters most, because the document takes its locator-as-hint from Dhall (line 298).
In Dhall the URL is harmless because the semantic hash erases it.
The document rejected the semantic hash, correctly, and kept the URL.
The byte hash is what turns the hint into identity.

**Systems that put the location inside an immutable or pinned artifact, and what followed.**

- **Zig** is the closest analogue: `url` plus `hash` in `build.zig.zon`, which is normally among the hashed files.
  Its docs state the intent as "packages do not come from a `url`; they come from a `hash`. `url` is just one of many possible mirrors" (verified).
  That a dependency's `url` therefore changes the dependent's hash is inferred from `Fetch.zig`; no issue says it outright.
  A user whose build broke on a deleted tag wrote that rewriting URLs "doesn't work for transitive dependencies (you're not going to fork them all and change the URLs)", and the thread asks for a proxy and a top-level override (verified, ziggit.dev/t/dependencies-proxy/12996).
  Open proposals add mirror lists (#14291) and peer-to-peer fetch by hash (#23236).
- **Maven.** Brian Fox, 2009: repositories declared in a POM "will be burned forever into your released POMs… if the URLs change down the road, anyone consuming your POMs will face these broken URLs" (verified).
  It became a security fix: CVE-2021-26291 covered abandoned domains named in released POMs, and "because uploaded POMs to Maven Central are immutable, a change for Maven was required" (verified, Maven 3.8.1 notes).
  The location belongs in `settings.xml`.
- **npm.** `package-lock.json` records a `resolved` URL beside `integrity`.
  That caused "install failures when changing the configured registry", and npm 8.10.0 (2022) added `omit-lockfile-registry-resolved` (verified).
- **Go.** The import path is name and location at once.
  The `Sirupsen`→`sirupsen` rename and the move from `code.google.com/p/go.*` to `golang.org/x/*` each made importers edit source (verified).
  The answers were all outside the source: `GOPROXY`, vendoring, and `replace`, which applies "only in the main module".
- **Deno, web import maps.** The import maps explainer: "it would not make sense for a library to include an import map… control of which URLs are used for each package [should] stay with the application author" (verified).
  JSR rejects packages with HTTPS imports (verified).

Every ecosystem with URL hints also grew a by-hash channel on the side: Nix and Nixpkgs hashed mirrors, Guix's content-addressed mirror list, Bazel's repository cache and `--downloader_config`, Go's proxy.
None of them went back.

**The opposite mistake.**
Nix and Bazel both document a stale hit when someone edits a URL and forgets the hash: the cache answers by hash and the new URL is never read.
Bazel now keys its cache on the URLs by default to catch it.
That is finding 4.
It cannot happen when no file names a location.

**Lookup by hash on existing infrastructure.**
Tested with the sha256 of git's `COPYING`.

- *Software Heritage* answers `GET https://archive.softwareheritage.org/api/1/content/sha256:<hex>/raw/` with the exact bytes (tested).
  Limits: 120 requests an hour anonymously, the default curl User-Agent is refused, bulk use is against its terms, and a file is there only after a crawl, which can lag a push by days or more.
  It is the only zero-infrastructure resolver that works today.
- *IPFS.* For a file that fits one block (256 KiB by default), the CID is a fixed prefix plus the plain sha256, so it can be computed with no IPFS software (tested).
  The public gateways `ipfs.io` and `dweb.link` now refuse non-browser clients, so someone must pay to pin and serve.
- *GitHub, GitLab, Sourcehut* have no lookup by sha256, and git blob ids are SHA-1 over a header.
- *RFC 6920* (`/.well-known/ni/sha-256/…`) has no deployments I could find.
- *A static directory of files named by hash* is an established mirror protocol: `tarballs.nixos.org/sha256/<hex>` is plain S3 objects, Bazel's HTTP cache is `GET <base>/cas/<hex>`, and apt uses `by-hash/SHA256/<hex>` (all tested).

## Proposed replacement

### The principle

> A hashed file holds nothing that any tool must read to find bytes.

A sealed file is then a closed term: its own bytes plus the hashes of its children.

The document rejects search paths (line 1143), and rightly, for *names*: a search path can change what a word means.
A search for *bytes by hash* cannot change meaning.
It can only change whether loading succeeds, which T3 already allows ("the environment affects only whether loading succeeds").
So the lookup of a hash may be as configurable as you like without weakening any theorem.
That distinction is the thing the current document is missing.

### Import lines

```msh
import geo 'sha256:997e46a5…f502'   # gh:mitchpaulus/geo/geo.msh@v1.2
import h './helpers.msh'
```

- A sealed import is an alias and a hash.
- The free-form text is an ordinary `#` comment. No grammar, nothing to validate, and it cannot be mistaken for something that matters.
- `msh add` writes the source it was given as that comment.
- **Tools quote the comment and never obey it.** An error or `msh deps` prints it beside the hash. No tool opens a URL because a comment said so.
- A local import is unchanged: a relative path, allowed only in the root and in local files.

A path in a sealed file is a locator like any other, so sealed files hold no paths at all.

### Stores

A *store* is a directory of files named `<64 hex>.msh`.
That one layout is the user store, the vendoring format, and the mirror protocol.

Run-time lookup of a hash, with every hit re-hashed as today:

1. the user store (`$XDG_DATA_HOME/msh/store/sha256/`);
2. a store directory beside the root script, if present (fixed name, resolved against the root's directory, never the cwd);
3. fail, naming the alias, the importing file and line, the hash, the comment, and the `msh fetch` command.

One `open` per import on the normal path, and one more on a miss.
Step 2 is vendoring: commit the directory and a clone runs with no fetch and no network.
It replaces relative locators such as `'./vendor/geo.msh'`.

Three details the current document leaves open, whichever design you pick:

- A store entry that fails its hash is a *miss*, not a fatal error: move it aside, say so, and try the next store. "A mismatch is always fatal" (line 735) applied to the store lets one damaged file break every script that uses it.
- A store directory committed to git needs `-text` in `.gitattributes`. Otherwise `core.autocrlf` rewrites the bytes and every file in it mismatches. The error for a mismatch should detect CRLF and say so.
- GitHub recommends at most 3,000 entries per directory. A two-character fan-out (`ab/<hex>.msh`) is cheap to adopt now and awkward later.

### Fetching

`msh fetch FILE [SOURCE…]` fills the user store with the closure of FILE.
For each missing hash it asks, in order: the sources on the command line, then a per-user list of sources.
A *source* is:

- a local store directory;
- a URL template containing `{sha256}`, or a URL prefix (shorthand for `<prefix>/{sha256}.msh`). Any static file host serves the prefix form, and the template form reaches Software Heritage with no special case.

`FILE` may also be a bare `sha256:…`, which is what the REPL needs when an `import` typed at the prompt misses (the current error has no file to hand to `msh fetch`).
The hash is computed over the body after any `Content-Encoding` is undone.

Two rules make this work without per-file locations:

- **A child is looked for where its parent was found, first.** This is what line 717 wanted from relative locators, as a property of one fetch run, not of the file.
- **Publish closures.** `msh seal` (below) writes a whole closure into a store directory, so whoever hosts B also hosts D.

Running still never touches the network.
There is no default public source: asking a public service for a hash tells it what you depend on, including hashes of private files.
Go ships a default public proxy with an opt-out, and its docs warn that a private module path leaks when the private proxy misses.
Nix ships no default hashed mirror.

### Sealing replaces `rehash` and `freeze`

The working-copy link (which file on disk is this line?) is the second job the locator did.
The sealed/local split already answers it: during development, files import each other *by path with no hash*, so there is nothing to re-hash and nothing to drift.

`msh seal FILE --to DIR`:

- walks FILE's local imports bottom-up;
- for each file, replaces exactly the bytes of each path literal with `'sha256:<hex>'` of the sealed child, and changes nothing else;
- writes each result to `DIR/<hex>.msh` and prints FILE's hash.

The working copy is not modified.
Sealing is a function of the local tree's bytes, so the author and anyone else compute the same hashes from the same commit.

- A one-file library with no local imports is its own sealed form. `sha256sum` and a raw URL work directly, which is the case the docs steer authors toward (line 623).
- `msh add ALIAS SOURCE FILE` accepts a path or URL to an *unsealed* file, resolves its path imports relative to it for the duration of the command, seals, stores, and writes the line. `gh:owner/repo/path@ref` may name a tag or a branch.

Findings 3, 4 and 5 disappear: no sealed line names a neighbour file.

### Lineage

Finding the next version is the third job, and it is inherently a name.
It does not need a mechanism.
`msh add geo gh:mitchpaulus/geo/geo.msh@v1.3 app.msh` re-adds the alias and rewrites the line (`add` is already idempotent, line 1016).
The previous source is in the comment for the person to read.
`msh update` is not needed.

Updating always changes the hash on that line, so keeping the lineage note in the file never forces a change that was not happening anyway.
That is the difference between lineage and fetch location.

### Tools after the change

| Command | Does |
|---|---|
| `msh hash FILE` | prints `sha256:<hex>` |
| `msh add ALIAS SOURCE FILE` | fetch, seal if needed, verify, store, rewrite one line (hash plus comment) |
| `msh lookup SOURCE` | the same without FILE: prints the line |
| `msh fetch FILE [SOURCE…]` | fills the user store with FILE's closure |
| `msh seal FILE --to DIR` | writes FILE's sealed closure as a store directory |
| `msh deps FILE` | tree: alias, hash, comment, which store answered, duplicates |

Gone: `rehash`, `freeze`, `update`, the locator grammar, the commit-only rule, and step 2 of the old lookup order.

An optional later addition is a log in the user store, appended at fetch time: hash, source, date.
It is never read on the run path.
`msh deps` could print from it, and it is the `hash -> source` table from your canvas, kept as machine-local data.

## What it costs

1. **A copied script no longer tells a machine where to fetch.**
   Today `msh fetch script.msh` on a clean machine could work from the file alone.
   After the change the person gets an error that quotes the comment, and runs `msh fetch script.msh <source>`.
   Meaning is still single-file; fetchability is not.
2. **For a multi-file library, the import hash is not `sha256sum` of a file in the author's repository.**
   It is the hash of the sealed form.
   Leaf files and one-file libraries are unaffected.
   An author who wants the identity visible can commit the sealed store directory.
3. **One more concept**: sources. It replaces three locator schemes and their rules.

The root script is a special case worth knowing about.
With modules and scripts marked as different kinds of file (your canvas note), nothing ever points at a script by hash.
A location written in the *root* therefore forces no cascade, and the root is also the one place that could supply a location for a deep dependency.
If cost 1 turns out to hurt, a root-only `source` line is the fix that stays clear of your objection.
It is also where Go (`replace`), import maps and the Zig users' request all ended up: the application decides locations, never the library.
I would leave it out of v1.
The independent read disagreed with me here: it would keep locators in the root and in local files from the start, for fetchability.
I think local files should not have them, because a local file is what `seal` turns into a sealed one.

## Decisions for you

1. **Comment or grammar slot** for the free-form text. I recommend the comment.
2. **Quoted, never obeyed.** May any tool act on the text? I recommend no. The alternative is letting `msh add` with no source re-use it, which makes it a soft locator again.
3. **Seal as output** (recommended) or keep in-place `freeze`/`rehash`. In-place needs a path on sealed lines, which brings back findings 3, 4 and 5.
4. **Store directory beside the root**: found automatically (recommended), or only through a `--store` flag.
5. **Default public source**: none (recommended).
6. **Root-only `source` lines**: not in v1 (recommended). This is the one decision where the independent read went the other way.
7. **`msh add` arguments.** Your note has `msh add "gh:mitchpaulus/mylibrary" myscript.msh`; the document has `ALIAS LOCATOR FILE` (line 1016). With your form, the default entry file in a repository and the alias derived from it need rules.

## Adjacent findings

Outside hash lookup, but they touch it.

- **`VER` in modules.** Your edit to the "Two kinds of file" table says modules have no `VER`. Summary item 7, the `VER` section's Option B, the resolution pseudocode (`N_v`), T2 and the worked examples all still assume one per file. Your canvas note "modules have strict lists" removes the *capture* hazard (line 572). The *collision* hazard (line 571) remains: a sealed module defines `chunk2`, a later std adds `chunk2`, and under no-shadowing the module stops loading. The only repair is a rename, which is a new hash and a cascade. This needs a recorded decision.
- **Exports.** You removed the header `export` line from the file layout, and the canvas grammar is `MODULE defs* export-line`. Summary item 5, the visibility section, and the examples still put `export` in the header.
- **CR and BOM.** You commented out the CR/BOM row ("not relevant anymore"), and the canvas says "no requirements on line endings". Lines 424, 452 and 995 still reject CR and BOM in sealed files. If CR is allowed, the `.gitattributes` point above becomes the main cause of mismatches on Windows.
- **Naming a sealed file in messages.** Line 1212 uses the locator's file name. With a `mod.ts`-style convention (`design/modules.md`) every facade has the same base name, so this never distinguished much. Name a sealed file by its alias chain and short hash: `app → geo → s (sha256:f7e82352…)`.
- **The model has no locator and no comment**, so none of T1–T7 changes. T3's hypothesis "consistent stores" already covers several stores.

## Things I could not find

- `ai/modules.typ` cites six reports in `ai/modules-research/` (lines 3, 45, 1219–1226). That directory is not in the repository on this branch, so I could not check the document's claims against them.
- Not verified in the research: that Zig's `build.zig.zon` is always among the hashed files (it is when listed in `paths`); Guix's fallback order for git checkouts; whether BitTorrent kept trackers out of the infohash on purpose; lockfile churn between machines for npm (anecdotal); Roc's behaviour when a host dies (no mirror mechanism found).
- Software Heritage's crawl lag and its "save code now" endpoint are from memory.
