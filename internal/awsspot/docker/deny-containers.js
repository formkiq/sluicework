// GitHub invokes this hook before preparing job/service/action containers.
// These modes have not been qualified with the isolated worker profile.
process.stderr.write('This profile supports Docker shell steps only; GitHub job containers, services and Docker actions are not supported.\n')
process.exitCode = 1
