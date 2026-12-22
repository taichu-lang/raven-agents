package underlying

// ImageFormat is the file format of generated images. The empty value means "provider default" and is omitted
// from the wire request.
type ImageFormat string

const (
	ImageFormatPNG  ImageFormat = "png"
	ImageFormatJPEG ImageFormat = "jpeg"
	ImageFormatWebP ImageFormat = "webp"
)

// MediaType maps the format to its media type, defaulting to png. It is used to type results decoded from a
// generation response.
func (f ImageFormat) MediaType() MediaType {
	switch f {
	case ImageFormatJPEG:
		return MediaTypeImageJPG
	case ImageFormatWebP:
		return MediaTypeImageWebP
	default:
		return MediaTypeImagePNG
	}
}

// ImageQuality is the provider-neutral tier that trades the quality of an image for the time (and the tokens)
// it takes. A tier stands for both a resolution and an effort; each adapter maps it onto the parameters of its
// models, and leaves out the ones a model lacks. The empty value and "auto" mean "provider default".
type ImageQuality string

const (
	ImageQualityAuto ImageQuality = "auto"

	// ImageQualityLow is the fastest tier, for drafts: about 1K (ex: 1024x1024) with the least effort.
	ImageQualityLow ImageQuality = "low"

	// ImageQualityMedium balances quality and time: about 2K with a moderate effort.
	ImageQualityMedium ImageQuality = "medium"

	// ImageQualityHigh is the slowest tier, for final images: about 2K with a high effort. It stops short of
	// 4K, which takes minutes and is too heavy to send back to the models; ask for it with the request size.
	ImageQualityHigh ImageQuality = "high"
)

// Valid reports whether the quality is empty or one of the known tiers.
func (q ImageQuality) Valid() bool {
	switch q {
	case "", ImageQualityAuto, ImageQualityLow, ImageQualityMedium, ImageQualityHigh:
		return true
	default:
		return false
	}
}

// ImageBackground controls the background of generated images. The empty value means "provider default" and is
// omitted from the wire request.
type ImageBackground string

const (
	ImageBackgroundAuto        ImageBackground = "auto"
	ImageBackgroundTransparent ImageBackground = "transparent"
	ImageBackgroundOpaque      ImageBackground = "opaque"
)

// Well-known image sizes. Size stays free-form because providers accept arbitrary dimensions (ex: gpt-image-2
// accepts any WxH) or provider-specific tokens (ex: Seedream "2K"), so an enum cannot cover the space.
const (
	ImageSizeAuto      = "auto"
	ImageSizeSquare    = "1024x1024"
	ImageSizeLandscape = "1536x1024"
	ImageSizePortrait  = "1024x1536"
)
