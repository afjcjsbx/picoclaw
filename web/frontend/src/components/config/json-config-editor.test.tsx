import { fireEvent, render, screen } from "@testing-library/react"
import { describe, expect, it, vi } from "vitest"

import { JsonConfigEditor } from "./json-config-editor"

describe("JsonConfigEditor", () => {
  it("renders syntax-highlighted JSON behind the editable textarea", () => {
    const { container } = render(
      <JsonConfigEditor
        value={'{\n  "name": "picoclaw",\n  "port": 8080\n}'}
        onChange={() => {}}
      />,
    )

    const highlighted = container.querySelector("code.hljs")
    expect(highlighted).toBeInTheDocument()
    expect(highlighted?.querySelector(".hljs-attr")?.textContent).toBe('"name"')
    expect(highlighted?.querySelector(".hljs-string")?.textContent).toBe(
      '"picoclaw"',
    )
    expect(highlighted?.querySelector(".hljs-number")?.textContent).toBe("8080")
    expect(screen.getByRole("textbox")).toHaveValue(
      '{\n  "name": "picoclaw",\n  "port": 8080\n}',
    )
  })

  it("forwards edits and keeps the highlight layer aligned while scrolling", () => {
    const onChange = vi.fn()
    const { container } = render(
      <JsonConfigEditor value={'{"a":1}'} onChange={onChange} />,
    )

    const textarea = screen.getByRole("textbox")
    fireEvent.change(textarea, { target: { value: '{"a":2}' } })
    expect(onChange).toHaveBeenCalledWith('{"a":2}')

    textarea.scrollTop = 40
    textarea.scrollLeft = 12
    fireEvent.scroll(textarea)
    const highlightLayer = container.querySelector(
      "[data-picoclaw-json-editor] [aria-hidden] > div",
    )
    expect(highlightLayer).toHaveStyle({
      transform: "translate(-12px, -40px)",
    })
  })
})
