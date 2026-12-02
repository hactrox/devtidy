# devtidy

An offline cleanup tool for development projects on macOS.

## Usage

```sh
go build
./devtidy                      # Preview ~/projects
./devtidy -apply               # Recheck candidates and move them to the Trash
./devtidy ./my-project         # Preview a specific directory
./devtidy ./my-project -apply  # Clean that directory
```

Each candidate is listed with its size, type, and absolute path. In Git repositories, candidates must be untracked and ignored.

## Recognized items

| Project | Eligible files and directories |
| --- | --- |
| JavaScript / TypeScript dependencies | `node_modules/` matching an independent offline install from an npm v2/v3 lockfile, a text `bun.lock` (hoisted layout), or a supported `yarn.lock` (Classic or Yarn 3/4 with the `node-modules` linker). |
| Rust / Anchor | Verified Cargo `target/debug/` and `target/release/` directories, including supported cross-compilation targets. |
| Go | Executables whose module, main package, platform, and Git revision match the clean checkout. Supports standard names and literal output paths in simple, committed Makefiles. |
| Next.js | Manifest-listed JavaScript and CSS assets under `.next/`, and verified webpack pack caches. |
| TypeScript | Incremental `.tsbuildinfo` files with a matching tsconfig. |
| Python | Timestamp-based `__pycache__/*.pyc` files matching their source's modification time and size. |
| Hardhat / Foundry | `solidity-files-cache.json` in `cache/` or `cache_hardhat/` that references local contract sources. |

Dependency checks require a standalone registry install and locally cached archives whose hashes match the lockfile. For Bun, devtidy uses original tarballs from the npm cache. Yarn 3/4 also needs a locally installed CLI matching `packageManager`. Trees with edits, missing archives, or unsupported settings are kept.
