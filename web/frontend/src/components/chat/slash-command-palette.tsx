import {
  IconAdjustments,
  IconArrowsLeftRight,
  IconEraser,
  IconGauge,
  IconHelpCircle,
  IconListDetails,
  IconMessageQuestion,
  IconPlayerPlay,
  IconPlayerStop,
  IconPlugConnected,
  IconRotate,
  IconSparkles,
  IconTerminal2,
  IconUsers,
  IconVolume,
  type TablerIcon,
} from "@tabler/icons-react"
import { useLayoutEffect, useRef } from "react"
import { useTranslation } from "react-i18next"

import type { SlashPaletteItem } from "@/features/chat/slash-commands"
import { cn } from "@/lib/utils"

const PALETTE_MAX_HEIGHT_PX = 288
const PALETTE_CHROME_PX = 12

const SLASH_COMMAND_ICONS: Record<string, TablerIcon> = {
  "/start": IconPlayerPlay,
  "/help": IconHelpCircle,
  "/stop": IconPlayerStop,
  "/show": IconAdjustments,
  "/list": IconListDetails,
  "/use": IconSparkles,
  "/btw": IconMessageQuestion,
  "/switch": IconArrowsLeftRight,
  "/check": IconPlugConnected,
  "/clear": IconEraser,
  "/context": IconGauge,
  "/subagents": IconUsers,
  "/reload": IconRotate,
  "/voice": IconVolume,
}

interface SlashCommandPaletteProps {
  items: SlashPaletteItem[]
  selectedIndex: number
  onHover: (index: number) => void
  onChoose: (item: SlashPaletteItem) => void
}

export function SlashCommandPalette({
  items,
  selectedIndex,
  onHover,
  onChoose,
}: SlashCommandPaletteProps) {
  const { t } = useTranslation()
  const listRef = useRef<HTMLDivElement>(null)

  useLayoutEffect(() => {
    const option = listRef.current?.querySelector<HTMLElement>(
      `[data-palette-index="${selectedIndex}"]`,
    )
    if (typeof option?.scrollIntoView === "function") {
      option.scrollIntoView({ block: "nearest" })
    }
  }, [selectedIndex])

  return (
    <div
      role="listbox"
      aria-label={t("chat.slash.ariaLabel")}
      style={{ maxHeight: PALETTE_MAX_HEIGHT_PX }}
      className={cn(
        "border-border bg-popover text-popover-foreground absolute bottom-full left-1/2 z-30 mb-2 w-[calc(100%-0.5rem)] -translate-x-1/2 overflow-hidden rounded-lg border p-1.5 shadow-none",
      )}
    >
      <div
        ref={listRef}
        className="overflow-y-auto pr-0.5"
        style={{ maxHeight: PALETTE_MAX_HEIGHT_PX - PALETTE_CHROME_PX }}
      >
        {items.map((item, index) => {
          const Icon = SLASH_COMMAND_ICONS[item.command] ?? IconTerminal2
          const selected = index === selectedIndex
          return (
            <button
              key={item.command}
              type="button"
              role="option"
              data-palette-index={index}
              aria-selected={selected}
              onMouseEnter={() => onHover(index)}
              onMouseDown={(event) => {
                // Keep focus in the textarea so the caret stays where the user was typing.
                event.preventDefault()
                onChoose(item)
              }}
              className={cn(
                "flex min-h-[44px] w-full items-start gap-3 rounded-md px-3 py-2 text-left text-[13px] transition-colors outline-none select-none",
                selected
                  ? "bg-accent text-foreground"
                  : "text-foreground/90 hover:bg-muted",
              )}
            >
              <span
                className={cn(
                  "text-muted-foreground mt-0.5 flex h-7 w-7 shrink-0 items-center justify-center transition-colors",
                  selected && "text-foreground",
                )}
              >
                <Icon className="h-4 w-4" />
              </span>
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="text-foreground min-w-0 text-[13.5px] font-medium tracking-normal break-words">
                    {item.title}
                  </span>
                  {item.recent ? (
                    <span className="bg-muted text-muted-foreground font-label hidden shrink-0 rounded-md px-2 py-1 text-[10px] tracking-wide uppercase sm:inline-flex">
                      {t("chat.slash.recent")}
                    </span>
                  ) : null}
                  <span className="text-muted-foreground/60 ml-auto min-w-0 font-mono text-[12px] break-words">
                    {item.argHint
                      ? `${item.command} ${item.argHint}`
                      : item.command}
                  </span>
                </span>
                <span className="text-muted-foreground min-w-0 text-[13px] break-words">
                  {item.description}
                </span>
              </span>
            </button>
          )
        })}
      </div>
    </div>
  )
}
