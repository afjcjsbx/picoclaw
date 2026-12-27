import { IconCheck, IconCopy, IconFileText } from "@tabler/icons-react"
import { memo } from "react"
import { useTranslation } from "react-i18next"

import { Button } from "@/components/ui/button"
import { useCopyToClipboard } from "@/hooks/use-copy-to-clipboard"
import { formatMessageTime } from "@/hooks/use-pico-chat"
import { cn } from "@/lib/utils"
import type { ChatAttachment } from "@/store/chat"

interface UserMessageProps {
  content: string
  attachments?: ChatAttachment[]
  timestamp?: string | number
}

export const UserMessage = memo(function UserMessage({
  content,
  attachments = [],
  timestamp = "",
}: UserMessageProps) {
  const { t } = useTranslation()
  const { copy, isCopied } = useCopyToClipboard()
  const hasText = content.trim().length > 0
  const isCommand = content.trim().startsWith("/")
  const imageAttachments = attachments.filter(
    (attachment) => attachment.type === "image",
  )
  const audioAttachments = attachments.filter(
    (attachment) => attachment.type === "audio",
  )
  const copyMessageLabel = isCopied
    ? t("chat.copiedLabel")
    : t("chat.copyMessage")
  const formattedTimestamp =
    timestamp !== "" ? formatMessageTime(timestamp) : ""

  return (
    <div className="group flex w-full flex-col items-end gap-1.5">
      {imageAttachments.length > 0 && (
        <div className="flex max-w-[70%] flex-wrap justify-end gap-2">
          {imageAttachments.map((attachment, index) => (
            <img
              key={`${attachment.url}-${index}`}
              src={attachment.url}
              alt={attachment.filename || t("chat.uploadedImage")}
              className="max-h-72 max-w-full object-cover"
            />
          ))}
        </div>
      )}

      {audioAttachments.length > 0 && (
        <div className="flex max-w-[70%] flex-col items-end gap-2">
          {audioAttachments.map((attachment, index) => (
            <audio
              key={`${attachment.url}-${index}`}
              src={attachment.url}
              controls
              preload="metadata"
              aria-label={attachment.filename || t("chat.uploadedAudio")}
              className="h-10 max-w-full"
            />
          ))}
        </div>
      )}

      {hasText && (
        <div className="max-w-[70%]">
          <div
            className={cn(
              "wrap-break-word whitespace-pre-wrap",
              isCommand
                ? "rounded-lg border border-[#2a2a33] bg-[#101013] px-4 py-3 font-mono text-[14px] text-[#f2f1e8] shadow-none"
                : "bg-surface text-foreground border-border rounded-lg rounded-tr-sm border px-4 py-3 text-[16px] leading-[1.7]",
            )}
          >
            {isCommand ? (
              <div className="flex items-start gap-2.5">
                <span className="text-pc-yellow font-medium select-none">
                  ❯
                </span>
                <span className="mt-[1px]">{content}</span>
              </div>
            ) : (
              content
            )}
          </div>
        </div>
      )}

      {attachments.some(
        (attachment) =>
          attachment.type !== "image" && attachment.type !== "audio",
      ) && (
        <div className="flex max-w-[70%] flex-wrap justify-end gap-2">
          {attachments
            .filter(
              (attachment) =>
                attachment.type !== "image" && attachment.type !== "audio",
            )
            .map((attachment, index) => {
              const card = (
                <>
                  <span className="bg-background text-muted-foreground border-border flex size-9 shrink-0 items-center justify-center rounded-md border">
                    <IconFileText className="size-4" />
                  </span>
                  <span className="min-w-0">
                    <span className="block max-w-48 truncate text-sm font-medium">
                      {attachment.filename || t("chat.uploadedFile")}
                    </span>
                    <span className="text-muted-foreground text-[11px]">
                      {attachment.filename?.split(".").pop()?.toUpperCase() ||
                        "FILE"}
                    </span>
                  </span>
                </>
              )
              const className =
                "bg-surface border-border flex w-fit max-w-full items-center gap-2 rounded-lg border px-3 py-2"

              return attachment.url ? (
                <a
                  key={`${attachment.url}-${index}`}
                  href={attachment.url}
                  download={attachment.filename}
                  className={`${className} hover:border-border-strong`}
                >
                  {card}
                </a>
              ) : (
                <div
                  key={`${attachment.filename}-${index}`}
                  className={className}
                >
                  {card}
                </div>
              )
            })}
        </div>
      )}

      {(formattedTimestamp || hasText || attachments.length > 0) && (
        <div className="text-muted-foreground flex items-center gap-1 px-1 font-mono text-[11px]">
          {formattedTimestamp && <span>{formattedTimestamp}</span>}
          {hasText && (
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className={cn(
                "size-6",
                "text-muted-foreground hover:text-foreground",
              )}
              onClick={() => void copy(content)}
              aria-label={copyMessageLabel}
              title={copyMessageLabel}
            >
              {isCopied ? (
                <IconCheck className="text-pc-orange size-3.5" />
              ) : (
                <IconCopy className="size-3.5" />
              )}
            </Button>
          )}
        </div>
      )}
    </div>
  )
})
