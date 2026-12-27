import { IconLoader2 } from "@tabler/icons-react"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

import type { UnavailableToolMessage } from "./tool-support"

export function SearchPanel({
  marketQuery,
  canSearchMarketplace,
  isMarketSearchInitialLoading,
  unavailableToolMessages,
  onMarketQueryChange,
  onSearchSubmit,
}: {
  marketQuery: string
  canSearchMarketplace: boolean
  isMarketSearchInitialLoading: boolean
  unavailableToolMessages: UnavailableToolMessage[]
  onMarketQueryChange: (value: string) => void
  onSearchSubmit: () => void
}) {
  const { t } = useTranslation()

  return (
    <div className="flex flex-col items-center justify-center space-y-6 py-8 text-center sm:py-12">
      <div className="space-y-2">
        <h2 className="font-display text-3xl font-medium tracking-[-0.025em] md:text-4xl">
          {t("pages.agent.skills.marketplace_title", {
            defaultValue: "Discover Skills",
          })}
        </h2>
        <p className="text-muted-foreground max-w-[600px] text-base md:text-lg">
          {t("pages.agent.skills.marketplace_description")}
        </p>
      </div>

      <form
        className="w-full max-w-2xl px-4 md:px-0"
        onSubmit={(event) => {
          event.preventDefault()
          onSearchSubmit()
        }}
      >
        <div className="group relative flex items-center justify-center">
          <Input
            value={marketQuery}
            onChange={(event) => onMarketQueryChange(event.target.value)}
            placeholder={t("pages.agent.skills.marketplace_search_placeholder")}
            className="border-border-strong bg-surface focus-visible:border-ring h-12 w-full rounded-lg pr-20 pl-5 text-sm transition-colors md:min-w-[520px]"
            disabled={!canSearchMarketplace}
          />
          <Button
            type="submit"
            className="absolute top-1/2 right-1.5 h-9 -translate-y-1/2 rounded-md px-4 font-medium transition-colors"
            disabled={
              !canSearchMarketplace ||
              isMarketSearchInitialLoading ||
              marketQuery.trim() === ""
            }
          >
            {isMarketSearchInitialLoading ? (
              <IconLoader2 className="size-4 animate-spin" />
            ) : (
              <span>
                {t("pages.agent.skills.marketplace_search_action", {
                  defaultValue: "Search",
                })}
              </span>
            )}
          </Button>
        </div>
      </form>

      {unavailableToolMessages.length ? (
        <div className="mx-auto flex w-full max-w-3xl flex-col gap-3 pt-2">
          {unavailableToolMessages.map((item) => (
            <div
              key={item.key}
              className="border-border bg-surface border-l-pc-yellow rounded-lg border border-l-[3px] px-4 py-3 text-left text-sm"
            >
              <div className="font-medium">{item.label}</div>
              <div className="mt-1 leading-6">{item.message}</div>
            </div>
          ))}
        </div>
      ) : null}
    </div>
  )
}
