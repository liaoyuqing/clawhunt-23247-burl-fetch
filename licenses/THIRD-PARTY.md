# Third-party and provenance notes

## Original work

The Burl package name, the scenario text, the starter implementation, the
reference patch, the three wrong patches, the synthetic origin, the hidden
tests, the benchmark, the evaluator and the rubric were written for this task.
They are not derived from any real package manager, production log, private
registry or third-party source file. The bundle payloads are generated
deterministically from fixed seeds; no real package data or customer data is
included.

## Toolchain and container

| Component | Source | License | Use |
| --- | --- | --- | --- |
| Go 1.24 toolchain | https://go.dev/dl/ | BSD-3-Clause (https://go.dev/LICENSE) | build, test, benchmark |
| golang:1.24-bookworm image | https://hub.docker.com/_/golang | Go BSD-3-Clause plus Debian package licenses | task environment |
| GNU Make (in image) | Debian package | GPL-3.0-or-later | evaluation entry point |
| Git (in image) | Debian package | GPL-2.0-or-later | applying patches in the evaluator |

No third-party Go modules are imported. `go.mod` contains only `module burl`
and the Go version directive.

## Licenses of this package

* Code, tests, patches and evaluator scripts: MIT (root `LICENSE`).
* Task text and rubric documents: CC BY 4.0 (`licenses/CC-BY-4.0.txt`).
* You may use, reproduce, modify, evaluate on and train on this package,
  including redistributing modified versions, subject to the attribution
  notices above.

## Related public work

* https://github.com/liaoyuqing/clawhunt-3182-monitoring-stack
* https://github.com/liaoyuqing/clawhunt-3307-workbench-ui-kit

These repositories demonstrate reproducible engineering and evidence delivery
capability for the author. Neither contains a package-manager fetcher, and no
code or data from them is reused here.

