import type { ComponentType } from "react";
import {
  Activity,
  Archive,
  BarChart3,
  Bell,
  BookOpen,
  Bot,
  Box,
  Briefcase,
  Calendar,
  CheckSquare,
  ClipboardList,
  Clock,
  Code2,
  Cpu,
  Database,
  FileText,
  Folder,
  Globe,
  Inbox,
  KeyRound,
  Layers,
  LayoutGrid,
  LifeBuoy,
  Link,
  Lock,
  Mail,
  MessageCircle,
  Package,
  Rocket,
  Search,
  Send,
  Server,
  Share2,
  Shield,
  Sparkles,
  Store,
  Terminal,
  Users,
  Workflow,
  Wrench,
  Zap,
} from "lucide-react";

export type CatalogIconPreset = {
  id: string;
  label: string;
  group: "brand" | "lucide";
};

export const BRAND_ICON_PRESETS: CatalogIconPreset[] = [
  { id: "brand:atlas", label: "Atlas", group: "brand" },
  { id: "brand:crew", label: "Crew", group: "brand" },
  { id: "brand:forms", label: "Forms", group: "brand" },
  { id: "brand:links", label: "Links", group: "brand" },
  { id: "brand:sites", label: "Sites", group: "brand" },
  { id: "brand:echo", label: "Echo", group: "brand" },
  { id: "brand:wire", label: "Wire", group: "brand" },
  { id: "brand:pulse", label: "Pulse", group: "brand" },
  { id: "brand:mail", label: "Mail", group: "brand" },
  { id: "brand:tape", label: "Tape", group: "brand" },
];

type LucideIconComponent = ComponentType<{ size?: number; strokeWidth?: number }>;

const LUCIDE_ICON_MAP: Record<string, { label: string; icon: LucideIconComponent }> = {
  "lucide:box": { label: "Box", icon: Box },
  "lucide:activity": { label: "Activity", icon: Activity },
  "lucide:archive": { label: "Archive", icon: Archive },
  "lucide:bar-chart-3": { label: "Analytics", icon: BarChart3 },
  "lucide:bell": { label: "Notifications", icon: Bell },
  "lucide:book-open": { label: "Knowledge", icon: BookOpen },
  "lucide:bot": { label: "Agent", icon: Bot },
  "lucide:briefcase": { label: "Business", icon: Briefcase },
  "lucide:calendar": { label: "Calendar", icon: Calendar },
  "lucide:check-square": { label: "Tasks", icon: CheckSquare },
  "lucide:clipboard-list": { label: "Forms", icon: ClipboardList },
  "lucide:clock": { label: "Schedule", icon: Clock },
  "lucide:code-2": { label: "Code", icon: Code2 },
  "lucide:cpu": { label: "Compute", icon: Cpu },
  "lucide:database": { label: "Database", icon: Database },
  "lucide:file-text": { label: "Documents", icon: FileText },
  "lucide:folder": { label: "Files", icon: Folder },
  "lucide:globe": { label: "Web", icon: Globe },
  "lucide:inbox": { label: "Inbox", icon: Inbox },
  "lucide:key-round": { label: "Secrets", icon: KeyRound },
  "lucide:layers": { label: "Stack", icon: Layers },
  "lucide:layout-grid": { label: "Board", icon: LayoutGrid },
  "lucide:life-buoy": { label: "Support", icon: LifeBuoy },
  "lucide:link": { label: "Link", icon: Link },
  "lucide:lock": { label: "Security", icon: Lock },
  "lucide:mail": { label: "Mail", icon: Mail },
  "lucide:message-circle": { label: "Chat", icon: MessageCircle },
  "lucide:package": { label: "Package", icon: Package },
  "lucide:rocket": { label: "Launch", icon: Rocket },
  "lucide:search": { label: "Search", icon: Search },
  "lucide:send": { label: "Send", icon: Send },
  "lucide:server": { label: "Server", icon: Server },
  "lucide:share-2": { label: "Network", icon: Share2 },
  "lucide:shield": { label: "Shield", icon: Shield },
  "lucide:sparkles": { label: "AI", icon: Sparkles },
  "lucide:store": { label: "Store", icon: Store },
  "lucide:terminal": { label: "Terminal", icon: Terminal },
  "lucide:users": { label: "Team", icon: Users },
  "lucide:workflow": { label: "Workflow", icon: Workflow },
  "lucide:wrench": { label: "Tools", icon: Wrench },
  "lucide:zap": { label: "Fast", icon: Zap },
};

export const LUCIDE_ICON_PRESETS: CatalogIconPreset[] = Object.entries(LUCIDE_ICON_MAP).map(
  ([id, entry]) => ({ id, label: entry.label, group: "lucide" }),
);

export const ALL_CATALOG_ICON_PRESETS: CatalogIconPreset[] = [
  ...BRAND_ICON_PRESETS,
  ...LUCIDE_ICON_PRESETS,
];

function normalizeIconKind(kind?: string): string {
  const clean = (kind ?? "").trim();
  if (!clean) return "lucide:box";
  if (clean.startsWith("brand:") || clean.startsWith("lucide:")) return clean;
  // Backward compatibility for bare brand slugs (e.g. "atlas", "sites").
  const candidate = `brand:${clean}`;
  if (BRAND_ICON_PRESETS.some((p) => p.id === candidate)) return candidate;
  return "lucide:box";
}

export function CatalogAppIcon({ kind }: { kind?: string }) {
  const normalized = normalizeIconKind(kind);

  if (normalized === "brand:atlas") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="8" width="8" height="16" rx="2.2" fill="var(--pc-accent-text)" />
          <rect x="17" y="8" width="8" height="10" rx="2.2" fill="var(--pc-accent-text)" opacity="0.86" />
          <rect x="17" y="20" width="3.5" height="4" rx="1.4" fill="var(--pc-accent-text)" opacity="0.72" />
          <circle cx="23" cy="22" r="2.2" fill="var(--pc-accent-text)" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:crew") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="8" width="5" height="16" rx="2" fill="var(--pc-accent-text)" />
          <rect x="13.5" y="8" width="5" height="11" rx="2" fill="var(--pc-accent-text)" opacity="0.86" />
          <rect x="20" y="8" width="5" height="7" rx="2" fill="var(--pc-accent-text)" opacity="0.72" />
          <circle cx="22.5" cy="21" r="2.3" fill="var(--pc-accent-text)" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:forms") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="8" y="9" width="16" height="2.8" rx="1.4" fill="var(--pc-accent-text)" />
          <rect x="8" y="14.6" width="11" height="2.8" rx="1.4" fill="var(--pc-accent-text)" opacity="0.85" />
          <rect x="8" y="20.2" width="7" height="2.8" rx="1.4" fill="var(--pc-accent-text)" opacity="0.7" />
          <circle cx="22" cy="21.6" r="2.2" fill="var(--pc-accent-text)" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:links") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="7" y="7" width="8" height="8" rx="2.2" fill="var(--pc-accent-text)" />
          <rect x="17" y="7" width="8" height="12" rx="2.2" fill="var(--pc-accent-text)" opacity="0.88" />
          <rect x="7" y="17" width="8" height="8" rx="2.2" fill="var(--pc-accent-text)" opacity="0.72" />
          <rect x="17" y="21" width="8" height="4" rx="1.8" fill="var(--pc-accent-text)" opacity="0.95" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:sites") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="6" y="7" width="20" height="4.5" rx="1.5" fill="var(--pc-accent-text)" opacity="0.95" />
          <rect x="6" y="14" width="12" height="11" rx="2" fill="var(--pc-accent-text)" />
          <rect x="20" y="14" width="6" height="11" rx="2" fill="var(--pc-accent-text)" opacity="0.65" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:echo") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path d="M9.78 20.23A8.8 7.4 0 1 1 12.7 21.86L7.6 23.8Z" fill="var(--pc-accent-text)" />
          <circle cx="12.2" cy="15" r="1.4" fill="var(--pc-accent)" />
          <circle cx="16" cy="15" r="1.4" fill="var(--pc-accent)" />
          <circle cx="19.8" cy="15" r="1.4" fill="var(--pc-accent)" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:wire") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path d="M24.8 8.2 6.8 15.1l6.6 2.5Z" fill="var(--pc-accent-text)" />
          <path d="M24.8 8.2 13.4 17.6l3 6.6Z" fill="var(--pc-accent-text)" opacity="0.82" />
          <path d="M13.4 17.6 21.2 11.4" stroke="var(--pc-accent)" strokeWidth="1.4" strokeLinecap="round" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:pulse") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <path
            d="M10 11h12M10 11l6 10.5M22 11l-6 10.5"
            stroke="var(--pc-accent-text)"
            strokeWidth="2.1"
            strokeLinecap="round"
            opacity="0.72"
          />
          <circle cx="10" cy="11" r="3.2" fill="var(--pc-accent-text)" />
          <circle cx="22" cy="11" r="3.2" fill="var(--pc-accent-text)" opacity="0.86" />
          <circle cx="16" cy="21.5" r="3.5" fill="var(--pc-accent-text)" />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:mail") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect x="6.5" y="9.5" width="19" height="13" rx="2.6" fill="var(--pc-accent-text)" opacity="0.92" />
          <path
            d="M7.6 10.7 16 17.2l8.4-6.5"
            fill="none"
            stroke="var(--pc-accent)"
            strokeWidth="2.1"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      </span>
    );
  }
  if (normalized === "brand:tape") {
    return (
      <span className="catalog-icon" aria-hidden="true">
        <svg width="34" height="34" viewBox="0 0 32 32">
          <rect x="2" y="2" width="28" height="28" rx="8" fill="var(--pc-accent)" />
          <rect
            x="6.25"
            y="9"
            width="19.5"
            height="14"
            rx="2.6"
            fill="none"
            stroke="var(--pc-accent-text)"
            strokeWidth="2"
            strokeLinejoin="round"
          />
          <circle cx="11.75" cy="15.25" r="2.2" fill="none" stroke="var(--pc-accent-text)" strokeWidth="1.8" />
          <circle cx="20.25" cy="15.25" r="2.2" fill="none" stroke="var(--pc-accent-text)" strokeWidth="1.8" />
          <line x1="11.75" y1="17.45" x2="20.25" y2="17.45" stroke="var(--pc-accent-text)" strokeWidth="1.6" strokeLinecap="round" />
          <path
            d="M10.5 23l1.3-2.5h8.4L21.5 23"
            fill="none"
            stroke="var(--pc-accent-text)"
            strokeWidth="1.7"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
        </svg>
      </span>
    );
  }

  const lucideEntry = LUCIDE_ICON_MAP[normalized] ?? LUCIDE_ICON_MAP["lucide:box"];
  const Icon = lucideEntry.icon;
  return (
    <span className="catalog-icon catalog-icon--preset" aria-hidden="true">
      <Icon size={18} strokeWidth={2} />
    </span>
  );
}
