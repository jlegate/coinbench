# coinbench

Consistent, color-accurate coin photos from a copy stand and a DSLR.

> **Status:** early planning. Nothing here works yet; this describes where the
> project is headed.

Photographing one coin well is hard. Photographing hundreds so that they all
match is harder: the light drifts, white balance wanders, and every shiny or
dark coin fools the camera's meter. coinbench aims to take care of that, so you
can place a coin, focus, and shoot.

## What it aims to do

- **Live view in the browser**, with 5x and 10x magnification for precise manual
  focus.
- **Remote control** of shutter, ISO, aperture and capture over USB, without
  touching the camera.
- **Calibration profiles** that remember a lighting setup and bring every photo
  back to the same exposure and background.
- **Accurate color**, measured from the background in every frame and checked
  against a neutral grey card.
- **RAW first.** Get the exposure right in the camera, keep the original, and
  render a JPEG that needs as little correction as possible.
- **Adjustments for difficult coins**, so very bright or very dark surfaces keep
  their detail without disturbing the profile.

Later: automatic cropping and centering, and focus stacking.

## How it will work

A single Go program will run on your computer, drive the camera over USB, and
serve a web interface to your own browser. No cloud service and no account.

The first target is the Canon EOS Rebel T3i (EOS 600D) on Linux. Windows, macOS
and other cameras may follow.

## License

GPL 3 or later. See [LICENSE](LICENSE).
