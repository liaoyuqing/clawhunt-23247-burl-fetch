# Model trial

An independent clean-room trial of the finished task by a mainstream large model.

| Field | Value |
| --- | --- |
| Model | DeepSeek deepseek-v4.1-flash (DeepSeek Harness agent) |
| Inputs | `instruction.md` + starter module only; hidden tests, rubric, reference patch and evidence were not present in the clean room |
| Input digest | `input-digest.txt` (SHA-256 of each input and an aggregate) |
| Prompt | `prompt.md` (working path replaced by `<CLEAN_ROOM>`) |
| Time budget | 120 minutes stated in the prompt |
| Elapsed | started 19:52 +08:00; first solver process interrupted at 20:27; resumed 21:03; finished 21:18 (about 86 minutes wall clock) |
| Raw output | `raw-output.md`, `answer.md` |
| Final patch | `final.patch` (chunks.go, fetch.go, public_api_test.go, publish.go, state.go) |
| Independent rerun | `score.json`, `score-rounds.csv`, `rerun.log` |

## Result of the independent rerun

The evaluator applied `final.patch` to the starter module and ran the same
16 hidden race-detector tests, test-quality mutant checks, scope/style checks
and 2+7-round alternating benchmark used for the reference.

* gate: **pass**, score: **100 / 100** (code 20, test quality 20, scope 15, style 10, performance 35).
* hidden tests: 16/16 passed under `-race`; no blocking criterion triggered.
* added public test file: `public_api_test.go`; it passes on the starter and fails all three mutants.
* performance: median throughput 86.56 MiB/s vs starter 17.13 MiB/s = **5.05x**;
  interruption over-fetch ratio 0.00; peak RSS 27.18 MiB; peak concurrency 8 with 8 workers.
* So the quality bar of the task is achievable within the stated time budget:
  the model's final patch earned full marks on its first independent scoring.

## Notes

* The trial's first solver process was killed by a harness crash unrelated to the task.
  A continuation session of the same model resumed from its preserved workspace files;
  no reference, hidden test or other sealed material was ever placed in the clean room.
* The model self-reported 3.40x on an earlier 4-round run; the authoritative independent
  rerun above measured 5.05x on the full 2+7-round protocol.
* The model output is archived as evidence only and is not merged into the task package.
