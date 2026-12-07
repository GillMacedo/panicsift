# Roadmap

## Next
- Read the stack formats of gin's Recovery and chi's Recoverer, which today only show up as a "recovered panic" line with no code location
- Test on logs exported from a real cluster, and on Loki (`logcli`) and CloudWatch exports

## Later
- Join a crash to the deploy or image version running at the time, when the log names it
- Read a goroutine dump from a fatal error further, to show which other goroutine touched the same map
