/**
 * Thin local wrappers around @ui-sdk/react (https://ui-sdk.dev/) primitives.
 * Isolating UI SDK imports here keeps beta API churn contained to one file,
 * matching PocketContext Crew, Atlas, Forms and Links.
 */
import type * as React from "react";
import { Button as UIButton } from "@ui-sdk/react/button";
import { Tabs, TabsList, TabsPanel, TabsTab } from "@ui-sdk/react/tabs";
import {
  Accordion,
  AccordionHeader,
  AccordionItem,
  AccordionPanel,
  AccordionTrigger,
} from "@ui-sdk/react/accordion";
import {
  Dialog,
  DialogBackdrop,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@ui-sdk/react/dialog";
import {
  AlertDialog,
  AlertDialogBackdrop,
  AlertDialogClose,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogTitle,
} from "@ui-sdk/react/alert-dialog";
import { Switch as UISwitch, SwitchThumb } from "@ui-sdk/react/switch";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@ui-sdk/react/segmented-control";
import { Progress, ProgressIndicator, ProgressTrack } from "@ui-sdk/react/progress";
import { Radio, RadioGroup } from "@ui-sdk/react/radio";
import { Checkbox, CheckboxGroup } from "@ui-sdk/react/checkbox";

export type ButtonVariant = "primary" | "secondary" | "ghost" | "danger";
export type ButtonSize = "md" | "sm" | "icon";

export function Button({
  variant = "secondary",
  size = "md",
  className = "",
  type = "button",
  onClick,
  disabled,
  children,
  ...rest
}: {
  variant?: ButtonVariant;
  size?: ButtonSize;
  className?: string;
  type?: "button" | "submit" | "reset";
  onClick?: (event: React.MouseEvent<HTMLElement>) => unknown;
  disabled?: boolean;
  title?: string;
  id?: string;
  "aria-label"?: string;
  "aria-expanded"?: boolean;
  "aria-haspopup"?: "dialog" | "menu" | "listbox" | "tree" | "grid" | boolean;
  "aria-controls"?: string;
  "aria-describedby"?: string;
  "aria-pressed"?: boolean;
  "aria-busy"?: boolean;
  children?: React.ReactNode;
}) {
  const cls = [
    "pc-btn",
    `pc-btn--${variant}`,
    size !== "md" ? `pc-btn--${size}` : "",
    className,
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <UIButton
      type={type}
      disabled={disabled}
      onClick={onClick}
      className={cls}
      {...rest}
    >
      {children}
    </UIButton>
  );
}

export function Switch({
  checked,
  onCheckedChange,
  disabled,
  "aria-label": ariaLabel,
}: {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  "aria-label"?: string;
}) {
  return (
    <UISwitch
      checked={checked}
      disabled={disabled}
      aria-label={ariaLabel}
      onCheckedChange={(v) => onCheckedChange(Boolean(v))}
      className="pc-switch"
    >
      <SwitchThumb className="pc-switch-thumb" />
    </UISwitch>
  );
}

export {
  Accordion,
  AccordionHeader,
  AccordionItem,
  AccordionPanel,
  AccordionTrigger,
  AlertDialog,
  AlertDialogBackdrop,
  AlertDialogClose,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogTitle,
  Checkbox,
  CheckboxGroup,
  Dialog,
  DialogBackdrop,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogTitle,
  Progress,
  ProgressIndicator,
  ProgressTrack,
  Radio,
  RadioGroup,
  SegmentedControl,
  SegmentedControlItem,
  Tabs,
  TabsList,
  TabsPanel,
  TabsTab,
};
