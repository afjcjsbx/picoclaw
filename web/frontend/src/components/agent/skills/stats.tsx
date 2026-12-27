import { Card, CardContent } from "@/components/ui/card"
import { cn } from "@/lib/utils"

import { OriginIcon } from "./origin-badge"
import { getOriginAccentClasses } from "./origin-utils"
import type { SkillStatItem } from "./types"

export function Stats({ stats }: { stats: SkillStatItem[] }) {
  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
      {stats.map((stat) => (
        <Card key={stat.key} size="sm" className="border-border bg-card gap-3">
          <CardContent className="flex items-center justify-between pt-4">
            <div className="space-y-1">
              <div className="text-muted-foreground font-label text-[10px] font-medium tracking-[0.07em] uppercase">
                {stat.label}
              </div>
              <div className="font-display text-2xl font-medium tracking-[-0.02em]">
                {stat.count}
              </div>
            </div>
            <div
              className={cn(
                "border-border bg-surface rounded-md border p-2.5",
                getOriginAccentClasses(stat.origin),
              )}
            >
              <OriginIcon origin={stat.origin} />
            </div>
          </CardContent>
        </Card>
      ))}
    </div>
  )
}
