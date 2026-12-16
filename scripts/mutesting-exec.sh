#!/bin/sh
# go-mutesting exec hook: the mutator invokes this with the package under
# mutation as $1 (and the mutated source file as $2, unused here). A zero
# exit — the package's tests pass on the mutated code — lets the mutant
# survive; any other exit kills it. The mutator's own runner supplies the
# per-mutant timeout that `make mutant` gates at 5%.
go test "$1"
