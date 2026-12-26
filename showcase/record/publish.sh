#!/usr/bin/env bash
# publish.sh DIR: makes the clip and the stills from the frames, and prints them
# into the log as base64, for whoever cannot get the artifact.
set -euo pipefail
out=$1
cd "$out"
mkdir -p stills small
[ -f marks.txt ] || { echo "no scenes"; ls frames | tail; exit 0; }

# A desktop's console shows the QR code and the address with which its owner
# manages it in Flight Control. Blur them in every picture of a console.
for f in frames/*.png; do
  dark=$(convert "$f" -format '%[fx:p{370,240}.intensity<0.1&&p{1150,720}.intensity<0.1?1:0]' info: 2>/dev/null || echo 0)
  [ "$dark" != 1 ] || convert "$f" -region 560x380+355+270 -blur 0x14 "$f"
done

# A still per scene: the frame after the mark, when the screen had settled.
i=0
while read -r frame what; do
  i=$((i + 1))
  [ -f "frames/$frame" ] || frame=$(ls frames | tail -n 1)
  convert "frames/$frame" -resize 960x -quality 62 "stills/$(printf '%02d' "$i").jpg"
done <marks.txt

# The clip: only frames that differ from the one before, each with its caption.
last='' n=0
: >list.txt
for f in frames/*.png; do
  sum=$(convert "$f" -resize 160x -depth 4 rgb:- | sha256sum | cut -c1-16)
  [ "$sum" = "$last" ] && continue
  last=$sum
  caption=$(awk -v f="$(basename "$f")" '{n = $1; $1 = ""; if (!found && n >= f) {print substr($0, 2); found = 1}}' marks.txt)
  printf -v name '%05d' "$n"
  convert "$f" -resize 960x600 -background '#111418' -gravity north -extent 960x648 \
    -gravity south -font DejaVu-Sans -pointsize 20 -fill white -annotate +0+12 "$caption" "small/$name.png"
  n=$((n + 1))
done
ffmpeg -loglevel error -y -framerate 1.25 -i small/%05d.png -r 10 -c:v libx264 -preset veryslow -crf 30 \
  -pix_fmt yuv420p -movflags +faststart clip.mp4
ls -l clip.mp4 stills
cat marks.txt
for f in stills/*.jpg; do
  base64 -w 200 "$f" | sed "s/^/still $(basename "$f" .jpg) /"
done
base64 -w 200 clip.mp4 | sed 's/^/clip /'
