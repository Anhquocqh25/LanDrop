# ⚡ LanDrop — Chuyển file mạng nội bộ (LAN) siêu tốc

Phần mềm chuyển file ngang hàng trong cùng mạng WiFi/LAN, đóng gói thành **1 file `.exe` duy nhất (~7.2 MB)**, bật lên là chạy ngay không cần cài đặt.

## ✨ Tính năng chính
- **Tự động tìm thiết bị (Auto-Discovery):** Tự hiện danh sách các máy đang mở `LanDrop` trong cùng mạng WiFi/LAN, không cần nhập IP thủ công.
- **Truyền file Streaming:** Kéo thả nhiều file hoặc thư mục, truyền thẳng qua mạng nội bộ với tốc độ tối đa và rất ít RAM.
- **Gửi / Nhận qua mã QR (Android & Web):** Quét mã QR trên màn hình để gửi ảnh/file từ điện thoại lên PC hoặc tải file từ PC về điện thoại mà không cần cài thêm app.
- **Hiển thị thiết bị Web/QR:** Tự nhận diện khi điện thoại mở trang QR và hiển thị trực tiếp trên màn hình PC.
- **Giao diện Fluent Light (Windows 11):** Sáng dịu, hỗ trợ chuyển Sáng / Tối, nút gạt bật/tắt **Tự động nhận file**.

## 🚀 Cách sử dụng
1. Tải file `LanDrop.exe` tại mục **[Releases](../../releases/latest)**.
2. Mở trực tiếp `LanDrop.exe` (lần đầu tiên bấm **Allow access** nếu Windows Firewall hỏi quyền mạng nội bộ).
3. File nhận về được lưu mặc định tại `Downloads\LanDrop`.

## 🛠️ Tự biên dịch từ mã nguồn (Go 1.22+)
```powershell
go mod tidy
go build -ldflags "-H windowsgui -s -w" -o LanDrop.exe .
```
