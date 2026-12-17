import { useTranslation } from "react-i18next"

import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/components/ui/dialog"

export interface LightboxImage {
  url: string
  filename?: string
}

interface ImageLightboxProps {
  image: LightboxImage | null
  onClose: () => void
}

export function ImageLightbox({ image, onClose }: ImageLightboxProps) {
  const { t } = useTranslation()
  const title = image?.filename?.trim() || t("chat.uploadedImage")

  return (
    <Dialog
      open={image !== null}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <DialogContent
        showCloseButton
        className="[&_[data-slot=dialog-close]]:bg-background/80 block w-auto max-w-[calc(100vw-2rem)] bg-transparent p-0 ring-0 sm:max-w-[min(92vw,72rem)] [&_[data-slot=dialog-close]]:shadow-md [&_[data-slot=dialog-close]]:backdrop-blur"
      >
        <DialogTitle className="sr-only">{title}</DialogTitle>
        <DialogDescription className="sr-only">{title}</DialogDescription>
        {image && (
          <img
            src={image.url}
            alt={title}
            className="max-h-[85vh] max-w-full rounded-xl object-contain shadow-2xl"
          />
        )}
      </DialogContent>
    </Dialog>
  )
}
