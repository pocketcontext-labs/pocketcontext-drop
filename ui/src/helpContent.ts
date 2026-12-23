/**
 * Centralized, plain-English help content for Drop.
 * Both the "?" popovers (Help.tsx) and the Guide page (Guide.tsx) read from here.
 * Every key is also a stable Guide anchor (#/guide/<topic>).
 */

export type HelpEntry = {
  /** Display name shown in the Guide and popover aria-label. */
  name: string;
  /** Accessible name of the "?" button. */
  question: string;
  /** Plain-language explanation of what this is. */
  what: string;
  /** Practical guidance on what to do here. */
  action: string;
};

const pageEntries = {
  apps: {
    name: "Apps",
    question: "What is the Apps page?",
    what: "Your personal list of running and sleeping PocketContext apps. Each app lives on its own private disk with its own web address.",
    action: "Click an app to open it, check whether it is awake or sleeping, change its settings, or connect a custom domain.",
  },
  inbox: {
    name: "Action Inbox",
    question: "What is the Action Inbox?",
    what: "One place to review human-in-the-loop approvals and recover paused or failed runs across all your PocketContext Flow workflows — updated automatically in real time without waking sleeping apps.",
    action: "Step through items one by one with auto-advance, select multiple rows for bulk actions, retry from a failing step, or copy an AI investigation prompt with Flow and Drop MCP context.",
  },
  catalog: {
    name: "Catalog",
    question: "What is the Catalog?",
    what: "Ready-to-run PocketContext apps — like Crew, Atlas, Forms, Links, and Sites — that you can launch in one click with no server setup.",
    action: "Pick an app, give it a name, choose a size (Starter is great for most people), and Drop sets it up in seconds.",
  },
  credits: {
    name: "Credits",
    question: "How do Credits work?",
    what: "Pay-as-you-go balance with no monthly subscription. You only spend compute credits while an app is awake; sleeping apps cost zero compute.",
    action: "Check your balance and estimated days left here, buy a credit pack when you are ready, or request a higher app limit.",
  },
  usage: {
    name: "Usage",
    question: "How does Usage work?",
    what: "Measures compute, S3 storage, backup, and custom domain consumption in credits across your apps. Sleeping apps consume zero compute credits.",
    action: "Review per-app credit consumption, current awake rate, and your app quota here — covered under your organization’s Drop Enterprise agreement with no personal balance or top-ups required.",
  },
  backups: {
    name: "Backups",
    question: "What are Backups?",
    what: "Safe copies of your app’s database and files stored off the machine so you never lose your work.",
    action: "Turn on automatic daily or weekly backups, capture a manual snapshot anytime, or restore into the same app or a brand-new copy.",
  },
  schedules: {
    name: "Schedules",
    question: "What are Schedules?",
    what: "Automatic timers that wake one of your apps at set times (for example every morning or every Monday) to run a recurring job.",
    action: "Create a schedule, pick your local timezone, and let Drop wake the app on time and put it back to sleep afterward.",
  },
  connect: {
    name: "Connect an assistant",
    question: "What does Connect do?",
    what: "Links an AI assistant (like Claude, ChatGPT, Codex, or Antigravity) to your Drop account using one address (MCP).",
    action: "Copy the MCP address into your assistant’s connectors settings, approve access once, and ask it to list or manage your apps.",
  },
  support: {
    name: "Support",
    question: "What is Support for?",
    what: "One place to report a bug, ask a question, or request a higher app limit for Drop or any of your PocketContext apps.",
    action: "Open a ticket anytime. Technical details are optional and shown transparently before you send, and replies can notify you by email.",
  },
} satisfies Record<string, HelpEntry>;

const glossaryEntries = {
  "get-started": {
    name: "Get started checklist",
    question: "What is the Get started checklist?",
    what: "A short first-time walkthrough that guides you from an empty account to launching your first app and connecting an AI assistant.",
    action: "Follow the steps in order. Tick “Don’t show this again” whenever you feel comfortable — you can always re-enable tips from the Guide.",
  },
  "sleep-awake": {
    name: "Sleeping & awake apps",
    question: "What do sleeping and awake mean?",
    what: "Drop automatically puts an app to sleep after a few minutes without visits. Sleeping apps keep all your data safe and use zero compute credits.",
    action: "Just open your app’s link whenever you need it — Drop wakes it automatically in a few seconds.",
  },
  "credits-balance": {
    name: "Credits & pay-as-you-go",
    question: "How does pay-as-you-go pricing work?",
    what: "Instead of a fixed monthly fee per app, Drop deducts tiny amounts from your credit balance only for actual compute time while awake plus daily file storage.",
    action: "Buy a prepaid pack (starting at €5 for 500 credits) whenever you want. Unused credits stay on your account.",
  },
  "negative-balance": {
    name: "Negative balance allowance",
    question: "What is the negative balance allowance?",
    what: "A built-in trial buffer (for example down to −50 credits) so you can launch apps and test Drop before buying credits. It is an allowance, not free credit.",
    action: "Any negative balance is settled automatically from your next credit top-up. If you reach the floor, apps pause safely until you top up.",
  },
  "estimated-time": {
    name: "Estimated time left",
    question: "How is Estimated time left calculated?",
    what: "An estimate of how many days your available credits (including your negative balance allowance) will last based on recent daily usage.",
    action: "Because sleeping apps use zero compute credits, apps you use occasionally last much longer than a 24/7 awake estimate.",
  },
  "usage-rate": {
    name: "Current usage rate",
    question: "How is usage metered in credits?",
    what: "Apps consume compute credits only while awake (for example 1 credit/hour at 1×). Sleeping apps consume zero compute. S3 storage, backups, and custom domains are metered daily.",
    action: "Metered under your organization’s Drop Enterprise agreement — no balance, checkout, or automatic credit pauses apply.",
  },
  "app-limit": {
    name: "App limit",
    question: "What is the App limit?",
    what: "A soft safety cap on how many apps your account can create at once. Accounts with positive credits automatically get a higher limit.",
    action: "Need to run more apps? Click “Request increase” on the Credits page to open a quick billing ticket and tell us what you need.",
  },
  "compute-size": {
    name: "App size (RAM, CPU & Disk)",
    question: "What does App size control?",
    what: "RAM and Disk are your app’s memory and storage capacity. CPU share controls how fast your app responds under load. Bigger sizes use more credits while awake.",
    action: "Start with the smallest size for normal use — you can adjust RAM and CPU later from your app’s Settings tab.",
  },
  "memory-rightsizing": {
    name: "Memory telemetry & rightsizing",
    question: "How does Drop measure memory and recommend a size?",
    what: "Drop samples your app’s non-reclaimable working-set memory inside its microVM cgroup (excluding clean file page cache) plus kernel OOM and thrashing kills over the last 7 days at your current tier.",
    action: "Any OOM/thrash kill or sustained high peak triggers an immediate upsize recommendation. Downsize recommendations wait for enough real active hours and keep comfortable RAM and disk headroom. Use the observed tier as evidence for minimum_multiplier in your app manifest.",
  },
  "private-address": {
    name: "Private app address",
    question: "Who can access my app’s address?",
    what: "Every app gets its own *.pocketcontext.store web address protected by sign-in. Your notes, files, and data stay private to you.",
    action: "Open it directly from the Apps page. To publish a public website with PocketContext Sites, attach your own custom domain instead.",
  },
  "custom-domain": {
    name: "Custom domain",
    question: "What is a custom domain?",
    what: "Your own web address (like forms.yourcompany.com or www.yoursite.com) pointed to one of your Drop apps, with automatic HTTPS certificates.",
    action: "Open an app’s Settings, enter your domain, and copy the two DNS records shown into your domain registrar. Requires a positive credit balance.",
  },
  mcp: {
    name: "MCP (AI assistant connection)",
    question: "What is MCP?",
    what: "Model Context Protocol — a standard, secure way for AI assistants (Claude, ChatGPT, Codex, Antigravity) to connect to Drop and your PocketContext apps.",
    action: "Paste the MCP address from Connect into your AI app’s connectors settings and approve sign-in once. You can disconnect it anytime.",
  },
  "backups-restore": {
    name: "Backups & restore",
    question: "How does restoring a backup work?",
    what: "Each backup captures a complete point-in-time snapshot of your app’s data stored safely in encrypted object storage.",
    action: "Restore in place to rewind an app, or restore as a new app to test changes safely without touching the original.",
  },
  "cron-schedule": {
    name: "Scheduled jobs & timezone",
    question: "How do scheduled jobs work?",
    what: "A timer that runs a supported task inside your app on a repeating schedule (hourly, daily, weekly, or custom cron) in the timezone you choose.",
    action: "Pick an app, choose how often it should run, and check the Recent Runs list to see whether each run succeeded.",
  },
  "inbox-live": {
    name: "Live zero-wake inbox updates",
    question: "How does the Action Inbox stay live without waking sleeping apps?",
    what: "Workflows declaring action_inbox_v1 push new approvals, paused runs, and failures to Drop automatically as they happen. Opening the Action Inbox reads Drop’s cached projection, so sleeping workflows stay asleep and consume zero compute.",
    action: "Drop wakes a sleeping workflow only when you click Approve, Reject, Retry from Step, or Cancel Run.",
  },
  "inbox-review": {
    name: "Manual review & bulk triage",
    question: "How do manual reviews and bulk triage work?",
    what: "Manual review items are workflow runs that paused on purpose so a human can check an output (like an outbound email or CRM sync) before any external side effect happens.",
    action: "Use j/k or the arrow buttons to step through the queue with auto-advance, or check multiple rows (or Select page) to approve or reject a large backlog in bulk.",
  },
  "inbox-recovery": {
    name: "Needs attention, Retry & AI prompt",
    question: "How do I recover a paused or failed workflow run?",
    what: "Needs attention means a run paused safely (for example on an input schema mismatch) to avoid duplicate side effects; Failed means a step errored after retries. Retry from Step resumes from the failing step while reusing completed earlier steps.",
    action: "Click Copy prompt to copy a secret-redacted investigation prompt with Flow and Drop MCP tool hints straight into your AI assistant, or Retry from Step once the underlying issue is fixed.",
  },
  "app-usage": {
    name: "App usage & storage",
    question: "What does App usage show?",
    what: "Each app’s hourly compute rate while awake (0 while sleeping) plus daily estimates for file storage, backups, and bandwidth.",
    action: "Use this breakdown to see which apps use the most credits over time.",
  },
  diagnostics: {
    name: "Technical diagnostics",
    question: "What is included in technical diagnostics?",
    what: "Helpful metadata only — like app version, current status, recent event names, and account limits — so support can spot problems faster.",
    action: "You can preview the exact JSON before submitting or switch it off completely. Passwords, secrets, and private app data are never included.",
  },
} satisfies Record<string, HelpEntry>;

export type HelpPageTopic = keyof typeof pageEntries;
export type HelpGlossaryTopic = keyof typeof glossaryEntries;
export type HelpTopic = HelpPageTopic | HelpGlossaryTopic;

export const pageTopics = Object.keys(pageEntries) as HelpPageTopic[];
export const glossaryTopics = Object.keys(glossaryEntries) as HelpGlossaryTopic[];

export const helpContent: Readonly<Record<HelpTopic, HelpEntry>> = {
  ...pageEntries,
  ...glossaryEntries,
};

export const guideAnchor = (topic: HelpTopic) => `guide-${topic}`;
export const guideHash = (topic?: HelpTopic) =>
  topic ? `#/guide/${topic}` : "#/guide";

export function guideTopicFromHash(hash: string): HelpTopic | null {
  const match = /^#\/guide\/([^/?#]+)$/.exec(hash);
  return match && Object.hasOwn(helpContent, match[1])
    ? (match[1] as HelpTopic)
    : null;
}
