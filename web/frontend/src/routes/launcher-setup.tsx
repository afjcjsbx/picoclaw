import { IconLanguage, IconMoon, IconSun } from "@tabler/icons-react"
import { createFileRoute } from "@tanstack/react-router"
import * as React from "react"
import { useTranslation } from "react-i18next"

import { postLauncherDashboardSetup } from "@/api/launcher-auth"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { useTheme } from "@/hooks/use-theme"

function LauncherSetupPage() {
  const { t, i18n } = useTranslation()
  const { theme, toggleTheme } = useTheme()
  const [password, setPassword] = React.useState("")
  const [confirm, setConfirm] = React.useState("")
  const [submitting, setSubmitting] = React.useState(false)
  const [error, setError] = React.useState("")

  const onSubmit = async (e: React.FormEvent<HTMLFormElement>) => {
    e.preventDefault()
    setError("")
    if (password !== confirm) {
      setError(t("launcherSetup.errorMismatch"))
      return
    }
    setSubmitting(true)
    try {
      const result = await postLauncherDashboardSetup(password, confirm)
      if (result.ok) {
        globalThis.location.assign("/launcher-login")
        return
      }
      setError(result.error)
    } catch {
      setError(t("launcherSetup.errorNetwork"))
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="bg-background text-foreground flex min-h-dvh flex-col">
      <header className="border-border flex h-14 shrink-0 items-center justify-between gap-2 border-b px-4 sm:px-6">
        <div className="flex items-center gap-2.5">
          <span className="font-display text-[15px] font-medium tracking-[-0.015em]">
            PicoClaw
          </span>
        </div>
        <div className="flex items-center gap-2">
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline" size="icon" aria-label="Language">
                <IconLanguage className="size-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onClick={() => i18n.changeLanguage("en")}>
                English
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => i18n.changeLanguage("es")}>
                Español
              </DropdownMenuItem>
              <DropdownMenuItem onClick={() => i18n.changeLanguage("zh")}>
                简体中文
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
          <Button
            variant="outline"
            size="icon"
            type="button"
            onClick={() => toggleTheme()}
            aria-label={theme === "dark" ? "Light mode" : "Dark mode"}
          >
            {theme === "dark" ? (
              <IconSun className="size-4" />
            ) : (
              <IconMoon className="size-4" />
            )}
          </Button>
        </div>
      </header>

      <main className="pc-wave-bg flex flex-1 items-center justify-center p-4 sm:p-6">
        <div className="pc-frame-corners border-border bg-background relative w-full max-w-md rounded-lg border p-6 sm:p-8">
          <div className="border-border bg-surface text-muted-foreground font-label inline-flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-[10px] tracking-[0.08em] uppercase">
            <span aria-hidden="true" className="bg-pc-orange size-1.5" />
            PicoClaw Launcher
          </div>
          <h1 className="font-display mt-5 text-3xl leading-[1.05] font-medium tracking-[-0.03em]">
            {t("launcherSetup.title")}
          </h1>
          <p className="text-muted-foreground mt-2 text-sm leading-relaxed">
            {t("launcherSetup.description")}
          </p>
          <form className="mt-7 flex flex-col gap-5" onSubmit={onSubmit}>
            <div className="flex flex-col gap-2">
              <Label
                htmlFor="setup-password"
                className="text-muted-foreground font-label text-[10px] tracking-[0.08em] uppercase"
              >
                {t("launcherSetup.passwordLabel")}
              </Label>
              <Input
                id="setup-password"
                name="password"
                type="password"
                autoComplete="new-password"
                required
                minLength={8}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={t("launcherSetup.passwordPlaceholder")}
                className="h-10"
              />
            </div>
            <div className="flex flex-col gap-2">
              <Label
                htmlFor="setup-confirm"
                className="text-muted-foreground font-label text-[10px] tracking-[0.08em] uppercase"
              >
                {t("launcherSetup.confirmLabel")}
              </Label>
              <Input
                id="setup-confirm"
                name="confirm"
                type="password"
                autoComplete="new-password"
                required
                minLength={8}
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                placeholder={t("launcherSetup.confirmPlaceholder")}
                className="h-10"
              />
            </div>
            <Button type="submit" className="h-10 w-full" disabled={submitting}>
              {submitting ? t("labels.loading") : t("launcherSetup.submit")}
            </Button>
            {error ? (
              <p
                className="border-destructive/30 bg-destructive/5 text-destructive border-l-destructive rounded-md border border-l-[3px] px-3 py-2 text-sm"
                role="alert"
              >
                {error}
              </p>
            ) : null}
          </form>
        </div>
      </main>
    </div>
  )
}

export const Route = createFileRoute("/launcher-setup")({
  component: LauncherSetupPage,
})
