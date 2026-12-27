import { useLayoutEffect, useMemo, useRef } from "react"

import { Textarea } from "@/components/ui/textarea"
import { highlightCode } from "@/lib/code-highlight"
import { cn } from "@/lib/utils"

interface JsonConfigEditorProps {
  value: string
  onChange: (value: string) => void
  placeholder?: string
  className?: string
}

export function JsonConfigEditor({
  value,
  onChange,
  placeholder,
  className,
}: JsonConfigEditorProps) {
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const highlightLayerRef = useRef<HTMLDivElement>(null)
  const highlightedHtml = useMemo(() => highlightCode(value, "json"), [value])

  const syncScroll = () => {
    const textarea = textareaRef.current
    const highlightLayer = highlightLayerRef.current
    if (!textarea || !highlightLayer) {
      return
    }
    highlightLayer.style.transform = `translate(${-textarea.scrollLeft}px, ${-textarea.scrollTop}px)`
  }

  useLayoutEffect(() => {
    syncScroll()
  }, [value])

  return (
    <div
      data-picoclaw-json-editor=""
      className={cn(
        "relative min-h-0 flex-1 overflow-hidden rounded-lg border shadow-sm",
        className,
      )}
    >
      <div
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 overflow-hidden"
      >
        <div
          ref={highlightLayerRef}
          className="px-4 py-3 font-mono text-sm [overflow-wrap:normal] whitespace-pre"
        >
          <pre className="m-0 font-mono text-sm [overflow-wrap:normal] whitespace-pre">
            {highlightedHtml ? (
              <code
                className="hljs"
                dangerouslySetInnerHTML={{ __html: highlightedHtml }}
              />
            ) : (
              <code>{value}</code>
            )}
          </pre>
        </div>
      </div>
      <Textarea
        ref={textareaRef}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        onScroll={syncScroll}
        wrap="off"
        spellCheck={false}
        autoCapitalize="off"
        autoCorrect="off"
        placeholder={placeholder}
        className="caret-foreground placeholder:text-muted-foreground selection:bg-primary/20 absolute inset-0 field-sizing-fixed h-full min-h-0 w-full resize-none overflow-auto border-0 bg-transparent px-4 py-3 font-mono text-sm [overflow-wrap:normal] whitespace-pre text-transparent shadow-none focus-visible:ring-0"
      />
    </div>
  )
}
