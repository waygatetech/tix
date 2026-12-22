Expected `comment-reviewer` report for `sample.go`.

```
sample.go:6  narration
  comment: // start with zero
  action: delete

sample.go:9  narration
  comment: // loop over values
  action: delete

sample.go:14  banner
  comment: // ---------- helpers ----------
  action: delete

sample.go:16-17  commented-out
  comment: // total = total * 2 ... // log.Println(total)
  action: delete

4 findings.
```

Kept, not reported: the godoc comment on `Sum` (`sample.go:3`).
