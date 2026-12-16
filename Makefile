GOCYCLO := go run github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0
MUTATOR := go run github.com/zimmski/go-mutesting/cmd/go-mutesting@latest

# CI injects its coverage profile into make test's single go test run
# (make test TESTFLAGS=-coverprofile=cover.out); local runs stay plain.
TESTFLAGS :=

.PHONY: test mutant gocyclo-baseline

# `test` is the one local+CI quality bar: go test plus the cyclomatic
# gate (max < 9, avg < 4, production files only). gocyclo has no diff
# mode, so the gate is baseline-scoped: .gocyclo-baseline records every
# function's complexity at gate introduction — 34 legacy entries sit
# above 8 (10 of them even above the old golangci bar of 10). Legacy
# entries are pinned: a function fails only when it is new above 8 or is
# pushed above 8 past its recorded value; growth within <= 8 passes,
# bounded only by the avg < 4 budget (~13 points of headroom at avg
# 3.97). Keys are compared with "*" and parens stripped, so gocyclo's
# (*T).M and *T.M receiver spellings both match the baseline.
test:
	go test $(TESTFLAGS) ./...
	@$(GOCYCLO) -ignore '_test\.go$$' . | awk -v bl="$$(cat .gocyclo-baseline)" 'BEGIN{n=split(bl,r,"\n");for(i=1;i<=n;i++){m=split(r[i],f," ");if(m>=3&&f[1]~/^[0-9]+$$/){k=f[2]"."f[3];gsub(/[*()]/,"",k);base[k]=f[1]+0}}if(length(base)==0){print "gocyclo gate: .gocyclo-baseline missing or unparseable (make gocyclo-baseline re-pins it)";fatal=1}}($$1!~/^[0-9]+$$/){print "gocyclo gate: unparseable gocyclo output line: "$$0;fatal=1;next}{k=$$2"."$$3;gsub(/[*()]/,"",k);sum+=$$1;fn++;b=(k in base)?base[k]:0;if($$1>8&&$$1>b){print "gocyclo gate: complexity "$$1" (baseline "b") over max 8: "k" "$$4;fail=1}}END{if(fatal)exit 2;if(fn==0){print "gocyclo gate: gocyclo produced no output; nothing was enforced";exit 2}avg=sum/fn;if(avg>=4){printf "gocyclo gate: average complexity %.2f is not < 4\n",avg;fail=1}if(fail){printf "gocyclo gate RED: %d functions, avg %.2f\n",fn,avg;exit 1}printf "gocyclo gate ok: %d functions, avg %.2f (< 4), max 8 vs .gocyclo-baseline\n",fn,avg}'

# `mutant` is deliberately outside `test`: mutation testing reruns the
# suite once per mutant and would price `make test` out of daily use.
# Contract (task-stamped): go-mutesting over the production packages,
# mutation score >= 0.80, mutants timing out <= 5% of total (the
# mutator's own runner flags infinite-loop mutants as timeouts). The
# gate parses the tool's score line, so a format mismatch fails loudly
# instead of passing silently.
# ponytail: the mutator is pinned at @latest — this offline sandbox could
# not verify the installed version's --ignore-tests flag, exec-hook
# argument shape, score-line wording, or go.mod presence; the first
# online `make mutant` run in the test phase must confirm all four.
mutant:
	@$(MUTATOR) --exec ./scripts/mutesting-exec.sh --ignore-tests ./... | awk '/The mutation score is/{s=$$0;sub(/^.*mutation score is /,"",s);sub(/ .*/,"",s);line=$$0;sub(/^.*\(/,"",line);sub(/\).*$$/,"",line);n=split(line,p,/[^0-9]+/);killed=p[1]+0;lived=p[2]+0;invalid=p[3]+0;tmo=p[4]+0;total=p[5]+0}END{if(total==0){print "mutant gate: go-mutesting score line not found (or zero mutants generated)";exit 2}if(s+0<0.80){printf "mutant gate: mutation score %s is < 0.80 (killed %d, lived %d, invalid %d, timeout %d, total %d)\n",s,killed,lived,invalid,tmo,total;fail=1}if(tmo*20>total){printf "mutant gate: %d of %d mutants timed out, over the 5%% ceiling\n",tmo,total;fail=1}if(fail)exit 1;printf "mutant gate ok: mutation score %s >= 0.80, timeouts %d/%d <= 5%%\n",s,tmo,total}'

# Re-pin the cyclomatic baseline after legacy functions are refactored
# below the bar, or after a refactor legitimately shifts complexity.
# Entries land via a temp file swapped in only on success, so a failed
# gocyclo run (offline, toolchain hiccup) cannot wipe the gate's baseline;
# the doc header is regenerated alongside the entries.
gocyclo-baseline:
	@$(GOCYCLO) -ignore '_test\.go$$' . | LC_ALL=C sort -k2,3 > .gocyclo-baseline.tmp; \
	if [ -s .gocyclo-baseline.tmp ]; then \
	  { printf '%s\n' \
	      '# Cyclomatic baseline for the gocyclo gate in make test (max < 9, avg < 4):' \
	      '# per-function complexity of every production file at gate introduction.' \
	      '# Legacy entries are pinned: the gate fails a function only when it is new' \
	      '# above 8 or is pushed above 8 past its recorded value; growth within <= 8' \
	      '# is bounded only by the avg < 4 budget. Refactor legacy entries down,' \
	      '# then re-pin with:'; \
	    printf '#\t%s\n' 'make gocyclo-baseline'; \
	    cat .gocyclo-baseline.tmp; } > .gocyclo-baseline && rm -f .gocyclo-baseline.tmp; \
	else \
	  rm -f .gocyclo-baseline.tmp; \
	  echo 'gocyclo-baseline: gocyclo failed or produced no output; .gocyclo-baseline left untouched' >&2; \
	  exit 1; \
	fi
