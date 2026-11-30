// Mirrors billing_service.go:getDefaultImagePrice. The generic value is a
// project fallback, not a vendor quote for every image model.
export function imageDefaultPrice(model: string, size: string, perImage?: unknown) {
  const name=model.trim().toLowerCase().split('/').pop() ?? ''
  const large=size==='2K'||size==='4K'
  if(name==='grok-imagine-image-2.0') return large ? 0.08 : 0.06
  if(name==='grok-imagine-image-quality') return large ? 0.07 : 0.05
  if(['grok-imagine','grok-imagine-image','grok-imagine-edit'].includes(name)) return 0.02
  const base=typeof perImage==='number' && Number.isFinite(perImage) && perImage>0 ? perImage : 0.134
  return base * (size==='2K' ? 1.5 : size==='4K' ? 2 : 1)
}
