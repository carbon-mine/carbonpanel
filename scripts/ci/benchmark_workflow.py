# SPDX-License-Identifier: MPL-2.0
"""Generate the isolated full-PR benchmark mirror. No API calls or dispatch."""

from pathlib import Path
import re

WORKFLOWS = Path(__file__).resolve().parents[2] / '.github/workflows'
TARGET = WORKFLOWS / 'ci-benchmark.yml'
HEADER = '''# SPDX-License-Identifier: MPL-2.0
# Generated from ci.yml by python3 -m scripts.ci.benchmark_workflow. Do not edit.
name: CI contention benchmark
run-name: Benchmark ${{ inputs.experiment }} ${{ inputs.variant }} ${{ inputs.replica }}
on:
  workflow_dispatch:
    inputs:
      experiment:
        description: Unique batch ID from the controller
        required: true
        type: string
      revision:
        description: Approved main commit (full SHA)
        required: true
        type: string
      variant:
        description: Full PR topology
        required: true
        type: choice
        options: [baseline, A]
      count:
        description: Operator-approved batch size
        required: true
        type: choice
        options: ['1', '2', '3', '5', '8']
      replica:
        description: One-based replica within the bounded batch
        required: true
        type: choice
        options: ['1', '2', '3', '4', '5', '6', '7', '8']
permissions:
  contents: read
concurrency:
  group: ci-benchmark-${{ inputs.experiment }}-${{ inputs.replica }}
  cancel-in-progress: false

jobs:
'''
# Guard every root, not just scope. Introducing another dependency here would
# invalidate measurements of the independent jobs' start times.
GUARD = ("github.repository == 'carbon-mine/carbonpanel' && github.ref == 'refs/heads/main' && "
         "github.run_attempt == '1' && github.sha == inputs.revision && "
         "vars.CI_BENCHMARK_REVISION == github.sha && inputs.experiment != '' && "
         "vars.CI_BENCHMARK_BATCH == format('{0}:{1}:{2}', inputs.experiment, inputs.variant, inputs.count) && "
         "contains(fromJSON('[\"1\",\"2\",\"3\",\"5\",\"8\"]'), inputs.count) && "
         "fromJSON(inputs.replica) <= fromJSON(inputs.count) && "
         "contains(fromJSON('[\"baseline\",\"A\"]'), inputs.variant) && "
         "contains(fromJSON('[\"1\",\"2\",\"3\",\"4\",\"5\",\"6\",\"7\",\"8\"]'), inputs.replica)")

SCOPE = '''      - name: Generate full-scope PR lanes
        id: race
        env:
          VARIANT: ${{ inputs.variant }}
          EXPERIMENT: ${{ inputs.experiment }}
        run: |
          [[ "$EXPERIMENT" =~ ^[0-9a-f]{32}$ ]]
          python3 - <<'PY' >> "$GITHUB_OUTPUT"
          import json, os
          from scripts.ci.race_matrix import race_matrix
          layout = {"baseline": (1, 2), "A": (2, 3)}[os.environ["VARIANT"]]
          print("race_matrix=" + json.dumps(race_matrix(*layout)))
          PY
'''
RACE = '''          RACE_LANE: ${{ matrix.lane }}
          VARIANT: ${{ inputs.variant }}
        run: |
          case "$VARIANT:$RACE_LANE" in
            baseline:packages|baseline:services-[12]) args=("$RACE_LANE") ;;
            A:packages-[12]) args=("$RACE_LANE" --count 2 --parallel 2) ;;
            A:services-[123]) args=(split services "${RACE_LANE#services-}" 3) ;;
            *) exit 1 ;;
          esac
          python3 scripts/ci/race_ci.py "${args[@]}" --timings "$RUNNER_TEMP/race.json"
      - name: Retain only race inventory and timings for comparison
        uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        with:
          name: benchmark-${{ github.run_id }}-${{ matrix.lane }}
          path: ${{ runner.temp }}/race.json
          if-no-files-found: error
          retention-days: 3
'''


def render():
    source = (WORKFLOWS / 'ci.yml').read_text(encoding='utf-8')
    work, gate = source.split('\n  # Require this single, unfiltered check on main.')
    jobs = work.split('\njobs:\n')[1]
    # Select only PR actions; compare lint and protocol changes to main's
    # first parent, never a moving branch tip or a user-provided ref.
    jobs = jobs[:jobs.index('      - name: Scope verified')] + SCOPE + jobs[jobs.index('\n  release-tools:'):]
    jobs = jobs.replace('      frontend_scope: ${{ steps.scope.outputs.frontend_scope }}\n', '')
    jobs = jobs.replace('      presentation_only: ${{ steps.scope.outputs.presentation_only }}\n', '')
    jobs = jobs[:jobs.index('      - name: golangci-lint (changed lines vs queued')] + jobs[jobs.index('      - name: Record full lint debt'):]
    jobs = jobs.replace('${{ github.event.pull_request.base.sha }}', 'HEAD^1')
    jobs = jobs[:jobs.index('      - name: Fetch base branch for Buf')] + jobs[jobs.index('      - name: Set up buf', jobs.index('  proto-breaking:')):]
    jobs = jobs[:jobs.index('      - name: buf breaking\n')] + '''      - name: buf breaking
        run: python3 scripts/ci/proto_breaking.py --base-sha "$(git rev-parse HEAD^1)"

''' + jobs[jobs.index('  test-frontend:'):]
    jobs = jobs.replace("        if: github.event_name == 'pull_request'\n", '')
    jobs = jobs.replace("matrix.lane == 'full' && 'Go Race Detector' || ", '')
    jobs = jobs.replace("${{ github.event_name == 'pull_request' && '--packaged-routes-only' || '' }}", '--packaged-routes-only')
    jobs = re.sub(r'^    if: github.event_name .*\n', '', jobs, flags=re.M)
    jobs = re.sub(r'^        include: .*$', '        include: ${{ fromJSON(needs.scope.outputs.race_matrix) }}', jobs, flags=re.M)
    jobs = jobs[:jobs.index('          CI_RACE_SUMMARY:')] + RACE + jobs[jobs.index('\n  lint-proto:'):]
    jobs = re.sub(r'^  ([\w-]+):\n', rf'  \1:\n    if: {GUARD}\n', jobs, flags=re.M)
    needs = gate[gate.index('    needs:\n'):gate.index('    permissions: {}')]
    return HEADER + jobs + f'''  benchmark-gate:
    name: Benchmark / Gate
    if: always() && {GUARD}
{needs}    permissions: {{}}
    runs-on: ubuntu-latest
    steps:
      - name: Require every benchmark job, no skips
        env:
          RESULTS: ${{{{ toJSON(needs) }}}}
        run: |
          python3 - <<'PY'
          import json, os
          jobs = json.loads(os.environ['RESULTS'])
          if len(jobs) != 17 or any(job['result'] != 'success' for job in jobs.values()):
              raise SystemExit('Incomplete benchmark replica')
          PY
'''


if __name__ == '__main__':
    TARGET.write_bytes(render().encode('utf-8'))
