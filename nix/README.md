# Nix image

## Build and test

From the repository root, run:

```sh
make image-nix
IMAGE=image-renderer-nix go test ./tests/acceptance/... -count=1
```

Docker with BuildKit runs Nix inside a Linux builder. On macOS, start Docker Desktop or OrbStack first. The build loads the image as `image-renderer-nix` and saves the archive to `dist/nix/<system>/image.tar.gz`. Use `NIX_IMAGE` to change the tag or `NIX_SYSTEM=x86_64-linux` or `aarch64-linux` to select the platform. Building for a different architecture requires Docker emulation. The Docker builder uses Docker's isolation with Nix's nested sandbox and syscall filtering disabled. On native Linux, use `nix build .#image` directly. For private CAs, see the [container configuration](../docs/sources/troubleshooting.md#nix-container).

[flake.lock](../flake.lock) pins Nixpkgs, including Go and Chromium. The image uses the upstream browser when the override is empty, equal, or older. A newer [chromium-info.json](chromium-info.json) selects the Nixpkgs Chromium recipe with the recorded source revisions and hashes. Nix uses a cached browser when available. Compiling it on a cache miss can take several hours.

The [Build workflow](../.github/workflows/build.yaml) builds and publishes the Nix image for amd64 and arm64 on same-repository PRs, pushes to `master`, and release tags. Release tags publish both `<version>-nix` and `latest-nix`. An active Chromium override selects `ubuntu-x64-3xlarge` for amd64 and `ubuntu-arm64-2xlarge` for arm64. [Docker Tests](../.github/workflows/docker-test.yaml) skips Nix acceptance while the override is active to avoid a second Chromium build on each architecture. Default-image acceptance still runs.

## Update Chromium

Renovate owns routine updates to `flake.lock`. Once the pin reaches or exceeds the override version, CI uses the ordinary runners and resumes Nix acceptance tests.

If a Linux stable fix is needed before the pinned Nixpkgs provides it, prepare an override in the renderer checkout. From the repository root on Linux with Nix, Git, and jq, run the updater from the **pinned Nixpkgs revision**. It may download several GiB of Chromium source and dependencies to compute hashes.

```sh
rev=$(jq -r '.nodes.nixpkgs.locked.rev' flake.lock)
work=$(mktemp -d)
(
  set -e
  cd "$work"
  git init -q
  git fetch --quiet --depth=1 https://github.com/NixOS/nixpkgs.git "$rev"
  git checkout --quiet --detach FETCH_HEAD
  recipe=pkgs/applications/networking/browsers/chromium
  jq -r '"Pinned Chromium \(.chromium.version)"' "$recipe/info.json"
  NIX_PATH="nixpkgs=$PWD" "$recipe/update.mjs" --chromium
  jq -S '{chromium}' "$recipe/info.json" > candidate.json
)
jq -r '"Candidate Chromium \(.chromium.version)"' "$work/candidate.json"
```

If the candidate is the newer release you need, copy the complete entry. Force the image derivation to evaluate on each architecture and check its build dependencies for that exact Chromium version. A plain `nix flake check --no-build` can pass even when the image cannot be built.

```sh
cp "$work/candidate.json" nix/chromium-info.json
check_image_chromium() (
  set -eu
  for system in x86_64-linux aarch64-linux; do
    image=$(nix eval --raw --no-update-lock-file ".#packages.$system.image.drvPath")
    printf '%s\n' "$system"
    nix-store --query --requisites "$image" | grep -F -- "-chromium-unwrapped-$1.drv"
  done
)
check_image_chromium "$(jq -er '.chromium.version' nix/chromium-info.json)"
```

### Adapt the pinned recipe for a new major release

Start with the candidate metadata alone. A major version bump can expose a missing entry during Nix evaluation or fail later when GN generates the build files or the compiler runs.

1. Find the most recent major update in the pinned Nixpkgs history. In the temporary checkout, run `git log --oneline -- "$recipe/common.nix"` with `recipe=pkgs/applications/networking/browsers/chromium`. If the fetch is too shallow, use `git fetch --deepen=500 https://github.com/NixOS/nixpkgs.git "$rev"`. Inspect the **whole commit or PR**. A fix may live in a build tool's own package.
2. Compare the pinned and candidate Chromium source trees. In the temporary checkout, read `.chromium.DEPS.src.rev` from `git show HEAD:"$recipe/info.json"` for the pinned revision and from `candidate.json` for the target. Check the recipe's major-version lookups against the target's `DEPS`, toolchain scripts, and dependency lockfiles. For each changed input, check whether the recipe uses a Git checkout, a separate archive, or vendored dependencies. Compute the hashes with the same fetchers the build uses. Keep existing inputs when the target still uses them.
3. Check inherited patches and build flags against the target source on both Linux architectures. Drop a patch for the override if its fix has landed. If a build fails, trace the first diagnostic to the component that owns it. A missing GN target calls for checking its feature guard. A rejected compiler flag calls for checking the pinned compiler version. Scope any backport or revert to the affected versions and architectures.
4. Put the necessary recipe changes under `nix/` and select them in [chromium.nix](chromium.nix) only for the affected override. If the candidate works with the pinned recipe, `chromium-info.json` is the entire change.

Two past transitions illustrate how the required edits vary.

- **157 → 158.** Evaluation of the 157 recipe stopped at the missing esbuild entry. The target still used the same esbuild version, but DevTools now shipped its JavaScript dependencies in a separate archive. Adding the version entry alone would have missed that build-time input. [157 recipe](https://github.com/NixOS/nixpkgs/blob/d5cc6833999746cffdfe0598f7bc801a57b887a9/pkgs/applications/networking/browsers/chromium/common.nix#L323) · [DevTools archive declaration](https://chromium.googlesource.com/devtools/devtools-frontend/+/047c90eca37c7170d826d72245d5df9281989cf3/DEPS#262)
- **158 → 159.** Nixpkgs added a Crubit revision with source and Cargo hashes, fixed linker selection in GN's own package, and backported an OpenXR dependency guard for Chromium 159. It also reverted a compiler flag for Chromium 159 and later when using LLVM older than 24. Each fix had a different scope. [Nixpkgs PR #599569](https://github.com/NixOS/nixpkgs/pull/599569/files)

### Verify and hand off the override

Make any new recipe files visible to the Git flake with `git add -N <path>`. Repeat the version check after the repair. With `chromium-info.json` temporarily set to `{}`, run `check_image_chromium` with the pinned version printed by the updater, then restore the candidate.

Leave the user a reviewable diff containing the metadata and any required recipe changes. Report the Chromium source evidence for each recipe change, the selected version on both architectures, and anything that still needs compilation to verify. The user reviews and pushes the branch and opens or updates a PR. Check both architecture builds on the PR. If either fails, use the first failing build command and its diagnostic to revise the patch.

When a Renovate pin catches up, selection automatically returns to Nixpkgs. Reset `chromium-info.json` to `{}` and remove any override-specific recipe changes in that PR.

## Update the Go builder

Keep the Go builder in [renderer.nix](renderer.nix) aligned with `go.mod`. When a PR updates Go or its dependencies, calculate `vendorHash` from the repository root using the updated files:

```sh
work=$(mktemp -d) &&
  GOTOOLCHAIN="go$(awk '$1 == "go" {print $2}' go.mod)" go mod vendor -o "$work/vendor" &&
  nix hash path --type sha256 "$work/vendor"
```

If the printed hash differs, update `vendorHash` in the same PR. This hashes the vendored file tree and requires no image build.
