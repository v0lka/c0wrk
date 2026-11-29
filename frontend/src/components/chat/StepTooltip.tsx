import { Tooltip, TooltipTrigger, TooltipContent } from '@/components/ui/tooltip'
import { TooltipMarkdown } from './TooltipMarkdown'
import { cn } from '@/lib/utils'

interface StepTooltipProps {
  children: React.ReactNode
  description: string
  enabled?: boolean
  /**
   * Extra classes appended to the tooltip content box, after the shared
   * shape below (e.g. code-wrap overrides for command tooltips rendered by
   * EllipsisHint). Keep them additive — the base classes stay authoritative.
   */
  contentClassName?: string
}

/**
 * Unified tooltip component for step descriptions.
 * Handles viewport-aware positioning with scrollable content.
 */
export function StepTooltip({ children, description, enabled = true, contentClassName }: StepTooltipProps) {
  if (!enabled || !description) {
    return <>{children}</>
  }

  return (
    <Tooltip>
      <TooltipTrigger asChild>{children}</TooltipTrigger>
      <TooltipContent
        align="start"
        sideOffset={8}
        collisionPadding={32}
        avoidCollisions={true}
        updatePositionStrategy="always"
        className={cn(
          'max-w-md w-auto max-h-[min(calc(var(--ui-vh)*0.7),calc(var(--radix-tooltip-content-available-height)-32px))] overflow-y-auto custom-scrollbar p-3',
          contentClassName,
        )}
      >
        <TooltipMarkdown content={description} />
      </TooltipContent>
    </Tooltip>
  )
}
