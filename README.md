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

```sh
lefthook install   # once: the pre-push hook runs gofmt, go vet and go test
go test ./...
```

`scripts/build-release.sh <version>` builds the release archives. Pushing a `v*` tag publishes them as a GitHub release.
