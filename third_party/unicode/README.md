# Unicode emoji data provenance

`emoji-test.txt` is an unmodified copy of the Unicode Emoji 18.0 test data,
with its version header:

```text
https://www.unicode.org/Public/18.0.0/emoji/emoji-test.txt
```

Its SHA-256 is:

```text
8f3735cda1f92a779d78af67cf86066bb1f07143dc22f2ac29394d9bc57ab21a
```

`LICENSE` is an unmodified copy of the Unicode License v3:

```text
https://www.unicode.org/license.txt
```

Its SHA-256 is:

```text
e7a93b009565cfce55919a381437ac4db883e9da2126fa28b91d12732bc53d96
```

`internal/emoji` generates its reaction emoji table from this file with
`go generate ./internal/emoji`. Moving to a newer Emoji version means
replacing this file from the matching official release, re-verifying both
copies, and regenerating the table.
