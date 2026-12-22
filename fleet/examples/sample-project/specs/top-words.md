# Top words

`Stats.Top(n, opts)` takes `TopOptions{Stop []string}`: words in `Stop`
(compared lower-cased) are left out before the cut to `n`. `n < 0` is every
word. Order: most frequent first, ties by word.

`wc -top N -stop FILE` reads stop words from FILE, one per line, `#` comments.

`wc -json` prints one object:

    {"name": "-", "lines": 1, "words": 3, "chars": 6, "bytes": 6,
     "top": [{"word": "a", "count": 2}]}

`top` is present only with `-top`. The keys are as above, in that order.
