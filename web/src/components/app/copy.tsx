import { type ComponentProps, useState } from "react";
import { defineMessages, useIntl } from "react-intl";
import { writeClipboard } from "@/lib/clipboard";
import { cn } from "@/lib/utils";
import { ActionButton } from "./index";

const m = defineMessages({
  copy: { defaultMessage: "Copy", id: "//OdwX", description: "A button copying something to paste elsewhere" },
  copied: { defaultMessage: "Copied ✓", id: "vHLaiZ", description: "A copy button's label once it has copied" },
});

type CopyProps = Omit<ComponentProps<typeof ActionButton>, "onClick"> & {
  // text is what is copied, or makes it when the button is pressed.
  text: string | (() => string);
  label?: string;
  // onCopy runs once it has copied, inside the click, as opening a window must.
  onCopy?: () => void;
};

// CopyButton copies its text and says so until it is copied from again.
export function CopyButton({ text, label, onCopy, ...props }: CopyProps) {
  const say = useIntl().formatMessage;
  const [copied, setCopied] = useState(false);
  return (
    <ActionButton
      {...props}
      onClick={() => {
        writeClipboard(typeof text === "function" ? text() : text);
        onCopy?.();
        setCopied(true);
      }}
    >
      {copied ? say(m.copied) : (label ?? say(m.copy))}
    </ActionButton>
  );
}

// SecretBox is something shown once, such as a secret or an address holding one, with a
// button to copy it. Key it by its value, so a new one starts afresh.
export function SecretBox({ value, label, className }: { value: string; label: string; className?: string }) {
  return (
    <div className={cn("flex flex-wrap items-center gap-2 rounded-lg border border-input bg-muted px-3 py-2", className)}>
      <code aria-label={label} className="min-w-0 flex-1 break-all font-mono text-xs">
        {value}
      </code>
      <CopyButton quiet size="xs" text={value} />
    </div>
  );
}
