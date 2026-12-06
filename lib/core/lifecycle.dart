enum CoreLifecycleOutcome { applied, coalesced, superseded }

final class CoreLifecycleResult {
  final int revision;
  final CoreLifecycleOutcome outcome;

  const CoreLifecycleResult({required this.revision, required this.outcome});
}
