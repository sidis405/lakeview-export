# lakeview-export

Download your whole Lakeview library to your own disk: every original, the captions and other files Lakeview made, and each video's details. Stop it whenever you like and run it again to go on. Every file gets a SHA-256 checksum.

## Install

Download the archive for your system from the [releases page](https://github.com/sidis405/lakeview-export/releases) (macOS, Linux and Windows, Intel and ARM), check it against `SHA256SUMS`, unpack it and put `lakeview-export` on your `PATH`.

Or, with Go installed: `go install github.com/sidis405/lakeview-export@latest`.

## Use

Make an API token in Lakeview with the `videos:read` and `operations:read` abilities, then:

```sh
export LAKEVIEW_TOKEN=...
lakeview-export download --to ~/lakeview-backup
```

The tool asks Lakeview for an export of the whole library, waits while Lakeview lists the files, then downloads them straight from storage, four at a time. If it stops (Ctrl-C, a dropped connection, a closed laptop), run the same command again: finished files are skipped and a half-downloaded file goes on from where it stopped.

| Flag | |
|---|---|
| `--to <folder>` | Where to put the export. Default `lakeview-export`. |
| `--renditions` | Also download the encoded Renditions. They are large and Lakeview can rebuild them from the original. |
| `--parallel <n>` | Files downloaded at once. Default 4. |
| `--new` | Start a new export instead of resuming the saved one, for a library that changed since. Video details are read again; files already downloaded are kept. |

`LAKEVIEW_URL` points the tool at another Lakeview address; the default is `https://withlakeview.com/api`.

## What you get

```
lakeview-backup/
  files/            every file, under the name Lakeview stores it
  metadata/<id>.json each video's details (title, description, fields, ...)
  export.json       which file belongs to which video, and what kind it is
  SHA256SUMS        a checksum for every file in files/
```

The originals and the files you uploaded always come. Captions, transcripts, posters and the other files Lakeview made come too. Download links expire after an hour; the tool fetches fresh ones by itself.

## Check a copy

```sh
lakeview-export verify ~/lakeview-backup
```

reads every file again and compares it with `SHA256SUMS`, for example after moving the copy to another disk. `sha256sum -c SHA256SUMS` in the folder does the same. While downloading, each file is also compared with the checksum storage keeps, where storage has one (files uploaded in one piece).

## Laravel

Building on Laravel? The Lakeview PHP SDK has its own export downloader.

## Development

Nothing runs on GitHub: every check and every release step runs on your machine.

```sh
lefthook install   # once per clone
go test ./...
```

**Gate.** `git push` runs the pre-push hook: gofmt, `go vet` and `go test -race`. If they pass and the push lands, the hook posts the `signoff/tests` and `signoff/lint` statuses that main requires before a merge. The working tree must match HEAD, or the push is refused. The verdict is in `signoff-after-push.log` inside the repo's git dir.

**Release.** From a clean checkout of main, with `gh` logged in:

```sh
scripts/release.sh 0.2.0
```

It runs the checks, builds the macOS, Linux and Windows archives with `SHA256SUMS` (`scripts/build-release.sh <version>` does that step alone, into `dist/`) and creates the GitHub release `v0.2.0` with `gh release create`, which also creates the tag. A version with a suffix such as `0.2.0-rc1` is published as a pre-release.
