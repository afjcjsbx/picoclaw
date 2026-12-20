import { Fragment, useMemo } from "react"
import { useTranslation } from "react-i18next"

import type { ModelInfo, ModelProviderOption } from "@/api/models"
import { ProviderIcon } from "@/components/models/provider-icon"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectSeparator,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

import { groupModelsByProvider } from "./model-selector-groups"

interface ModelSelectorProps {
  defaultModelName: string
  apiKeyModels: ModelInfo[]
  oauthModels: ModelInfo[]
  localModels: ModelInfo[]
  providerOptions?: ModelProviderOption[]
  disabled?: boolean
  onValueChange: (modelName: string) => void
}

function ModelAuthGroup({
  label,
  models,
  providerOptions,
  unknownProviderLabel,
}: {
  label: string
  models: ModelInfo[]
  providerOptions: ModelProviderOption[]
  unknownProviderLabel: string
}) {
  const providerGroups = useMemo(
    () => groupModelsByProvider(models, providerOptions, unknownProviderLabel),
    [models, providerOptions, unknownProviderLabel],
  )

  if (models.length === 0) return null

  return (
    <SelectGroup>
      <SelectLabel>{label}</SelectLabel>
      {providerGroups.map((group) => (
        <SelectGroup key={group.provider.key} className="scroll-my-0 p-0">
          <SelectLabel className="text-muted-foreground/80 flex items-center gap-1.5 px-3 py-1 text-[11px] font-medium tracking-normal normal-case">
            <span aria-hidden="true" className="inline-flex shrink-0">
              <ProviderIcon provider={group.provider} />
            </span>
            <span className="truncate">{group.provider.label}</span>
          </SelectLabel>
          {group.models.map((model) => (
            <SelectItem key={model.index} value={model.model_name}>
              {model.model_name}
            </SelectItem>
          ))}
        </SelectGroup>
      ))}
    </SelectGroup>
  )
}

export function ModelSelector({
  defaultModelName,
  apiKeyModels,
  oauthModels,
  localModels,
  providerOptions = [],
  disabled = false,
  onValueChange,
}: ModelSelectorProps) {
  const { t } = useTranslation()
  const unknownProviderLabel = t("chat.modelGroup.unknownProvider")
  const selectableModels = useMemo(
    () => [...apiKeyModels, ...oauthModels, ...localModels],
    [apiKeyModels, oauthModels, localModels],
  )
  const rawDefaultModel =
    defaultModelName &&
    !selectableModels.some((model) => model.model_name === defaultModelName)
      ? defaultModelName
      : ""

  const authGroups = [
    {
      key: "apikey",
      label: t("chat.modelGroup.apikey"),
      models: apiKeyModels,
    },
    {
      key: "oauth",
      label: t("chat.modelGroup.oauth"),
      models: oauthModels,
    },
    {
      key: "local",
      label: t("chat.modelGroup.local"),
      models: localModels,
    },
  ].filter((group) => group.models.length > 0)

  return (
    <Select
      value={defaultModelName}
      onValueChange={onValueChange}
      disabled={disabled}
    >
      <SelectTrigger
        size="sm"
        className="text-muted-foreground hover:text-foreground focus-visible:border-input h-8 max-w-[160px] min-w-[80px] bg-transparent shadow-none focus-visible:ring-0 sm:max-w-[220px]"
      >
        <SelectValue placeholder={t("chat.noModel")} />
      </SelectTrigger>
      <SelectContent position="popper" align="start">
        {rawDefaultModel && (
          <>
            <SelectItem value={rawDefaultModel}>{rawDefaultModel}</SelectItem>
            {authGroups.length > 0 && <SelectSeparator />}
          </>
        )}
        {authGroups.map((group, index) => (
          <Fragment key={group.key}>
            {index > 0 && <SelectSeparator />}
            <ModelAuthGroup
              label={group.label}
              models={group.models}
              providerOptions={providerOptions}
              unknownProviderLabel={unknownProviderLabel}
            />
          </Fragment>
        ))}
      </SelectContent>
    </Select>
  )
}
