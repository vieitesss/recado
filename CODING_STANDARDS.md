# Coding standards

Rules a reviewer checks in a diff.

## Tests

- Wait on an observable event, with `testenv.Eventually` or an equivalent poll, never on a fixed sleep.
- Compare performance with a baseline measured in the same run, never with an absolute time alone.
- State the proven cause of a flaky test in the commit that changes the test, because the fault may be in recado.
