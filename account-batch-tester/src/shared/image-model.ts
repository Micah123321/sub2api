// Model capability, not the transport protocol used by a channel.
export function isImageGenerationModel(model: string): boolean {
  const name = model.toLowerCase().split('/').pop() ?? ''
  return /^(gpt-image(?:-|$)|dall-e(?:-|$)|flux(?:[.-]|$)|imagen(?:-|$)|stable-diffusion|sdxl|grok-imagine-image)/.test(name) || /^(gemini|doubao).*(?:image|seedream)/.test(name)
}
