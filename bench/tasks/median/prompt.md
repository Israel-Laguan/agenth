Fix Median

Median in median.go is wrong for a list with an even number of values, where it must return the mean of the two middle ones. It also panics on an empty list, and it reorders the caller's slice. Fix all three.

Done when:
- Median of an even number of values is the mean of the two middle values.
- Median of an empty list is 0.
- Median leaves the caller's slice as it was.
- median_test.go covers the three cases and go test passes.
