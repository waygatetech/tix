Expected `comment-reviewer` report for `sample.go`.

```
sample.go:5  narration
  comment: // start with zero
  action: delete

sample.go:8  narration
  comment: // loop over values
  action: delete

sample.go:13  banner
  comment: // ---------- helpers ----------
  action: delete

sample.go:15-16  commented-out
  comment: // total = total * 2 ... // log.Println(total)
  action: delete

4 findings.
```

Kept, not reported: the godoc comment on `Sum` (`sample.go:3`).
