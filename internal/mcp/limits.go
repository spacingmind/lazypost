package mcp

// networkLimitsText is embedded in every tool description so an agent can
// write valid posts without consulting the documentation. Keep all numbers
// here and nowhere else in the package.
const networkLimitsText = `Network limits (validated before scheduling):
- X: 280 weighted characters per post. URLs always count as 23 characters; emoji and CJK characters count as 2 each. Up to 4 images per post.
- Instagram: at least 1 image is required (carousel up to 10 images). Caption max 2200 characters. Media must be publicly reachable by Meta over HTTPS.
- Facebook Page: text up to 63206 characters; photos are optional.
Times are RFC3339 in UTC (for example 2026-01-02T15:04:05Z). Queue slots are interpreted in the channel's own IANA timezone.`
