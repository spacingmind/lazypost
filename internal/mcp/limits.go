package mcp

// networkLimitsText is embedded in every tool description so an agent can
// write valid posts without consulting the documentation. Keep all numbers
// here and nowhere else in the package.
const networkLimitsText = `Network limits (validated before scheduling):
- X: 280 weighted characters per post. URLs always count as 23 characters; emoji and CJK characters count as 2 each. Up to 4 images per post.
- Instagram: at least 1 image is required (carousel up to 10 images). Caption max 2200 characters. Media must be publicly reachable by Meta over HTTPS.
- Facebook Page: text up to 63206 characters; photos are optional.
- Threads: 500 characters per post (an emoji counts as its UTF-8 bytes, URLs are not shortened); text only, one image, or a carousel of 2-20 JPEG/PNG images that Meta can reach over HTTPS. Optional per_channel_reply_control: everyone, accounts_you_follow or mentioned_only.
Times are RFC3339 in UTC (for example 2026-01-02T15:04:05Z). Queue slots are interpreted in the channel's own IANA timezone.`
