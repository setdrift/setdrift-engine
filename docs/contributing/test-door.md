<!-- written by internal/testguard's TestDoorDoc from the door's checks, run make docs after changing them -->

# Test door

Every test a pull request adds or changes must pass the test door, also called the Bouncer. It's a few cheap checks that read the test's source in under a second, for the plain signs of a test that can't be trusted. Run `make door` before you push. The pre-push hook runs it too, once `make hooks` turns the hooks on.

A test that was already on main when the door started and fails a check is listed in [internal/testguard/bouncer.tsv](https://github.com/setdrift/setdrift-engine/blob/main/internal/testguard/bouncer.tsv). It keeps its place until a pull request changes its code. From then on it has to pass like a new test. A row comes out once its test passes, and the list only shrinks.

A listed test is quarantined. CI's merge gate leaves it out, and the nightly quarantine workflow runs it three times and posts how it did in the run's summary, without failing anything. `make quarantine` runs them the same way. A row marked security stays in the gate, since a test guarding secrets or access gets fixed, never set aside. A pull request can't turn a security row to no.

| Check | What it looks for | How to pass |
|---|---|---|
| unseeded | random input no seed fixes, math/rand's global source, a clock seed, or crypto/rand with no `cryptotest.SetGlobalRandom` | seed it with a constant, `rand.New(rand.NewPCG(1, n))`, or call `cryptotest.SetGlobalRandom(t, 1)` first |
| sleep | a `time.Sleep`, or a wait on `time.After` or a new timer outside a select, straight in a test or subtest, outside a poll loop or work handed to a server | wait on a signal, a channel or a poll loop with a long deadline |
| port | a listen on an address, a literal or a const or variable set to one, with a port other than 0 | listen on port 0, or use `httptest.NewServer`, and read the address back |
| internet | a URL or host, a literal or a const or variable set to one, in an HTTP call, dial or lookup that isn't local or reserved for examples | serve the answer from `httptest`, or use an `example.com` or `.invalid` name |
| write | a write, create or mkdir on a path, a literal or a const or variable set to one, or `os.TempDir`, outside an if that asks for it, a golden `-update`, another flag or an env var | write under `t.TempDir()` |
| noassert | a test that never calls `t.Error`, `t.Fatal` or `t.Fail` and never hands `t` to a helper | check the result and fail on a wrong one |
| skip | a `t.Skip` straight in the test's body, under no condition | skip only under a condition, like a missing tool, or delete the test |
| global | `os.Setenv`, `os.Chdir` or a change to a package variable, an assignment, `++` or `+=`, or one to its entry or field, that no `defer`, `t.Cleanup`, `t.Setenv`, `t.Chdir` or restore function puts back | use `t.Setenv` or `t.Chdir`, or put the old value back in `t.Cleanup` |
| shell | a shell test, a `-test.sh` or `_test.sh` file, that never mentions a timeout | run it, or its slow steps, under `timeout` |

A check that misreads a test can be answered in `doorAllowed` in internal/testguard/door_test.go, with the reason, in the pull request.

The door reads a test and the helpers it calls in the same package, one call deep. It can't see what only shows when the test runs, like data races, map order, a time or memory budget set by the machine, or state left by an earlier test. The same-result-twice check catches those by running the changed tests twice. Each night the quarantine workflow also runs the whole suite twice, each run with its own shuffle seed, and once with the race detector, and lists the tests whose result differs.
